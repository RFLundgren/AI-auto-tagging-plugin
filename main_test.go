package main

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/navidrome/navidrome/plugins/pdk/go/action"
	"github.com/navidrome/navidrome/plugins/pdk/go/host"
	"github.com/navidrome/navidrome/plugins/pdk/go/pdk"
	"github.com/navidrome/navidrome/plugins/pdk/go/scheduler"
	"github.com/navidrome/navidrome/plugins/pdk/go/taskworker"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// resetMocks clears expectations/calls recorded on the shared PDK mock
// instances so each test starts from a clean slate.
func resetMocks() {
	host.ConfigMock.ExpectedCalls, host.ConfigMock.Calls = nil, nil
	host.KVStoreMock.ExpectedCalls, host.KVStoreMock.Calls = nil, nil
	host.SchedulerMock.ExpectedCalls, host.SchedulerMock.Calls = nil, nil
	host.SubsonicAPIMock.ExpectedCalls, host.SubsonicAPIMock.Calls = nil, nil
	host.TaskMock.ExpectedCalls, host.TaskMock.Calls = nil, nil
	host.HTTPMock.ExpectedCalls, host.HTTPMock.Calls = nil, nil
	pdk.PDKMock.ExpectedCalls, pdk.PDKMock.Calls = nil, nil
	pdk.PDKMock.On("Log", mock.Anything, mock.Anything).Return().Maybe()

	// Classifying always reads both vocabulary fields (via vocabularyFor), so
	// default them to "unset" (= use the built-in default list) for tests
	// that don't care about a custom vocabulary.
	host.ConfigMock.On("Get", "genreVocabulary").Return("", false).Maybe()
	host.ConfigMock.On("Get", "moodVocabulary").Return("", false).Maybe()

	// OnInit always reads classifyConcurrency to size the task queue - default
	// to "unset" (= use the built-in default of 2) so tests only need to
	// override it if they're specifically testing that.
	host.ConfigMock.On("GetInt", "classifyConcurrency").Return(int64(0), false).Maybe()

	// Classifying and Test Model read requestTimeoutSeconds - default to
	// "unset" (= defaultRequestTimeoutSeconds).
	host.ConfigMock.On("GetInt", "requestTimeoutSeconds").Return(int64(0), false).Maybe()

	// runScan checks and sets a "scan running" flag around every scan -
	// default to "no scan running" so scan tests only need to set up the
	// scan itself.
	host.KVStoreMock.On("Get", scanRunningKey).Return([]byte{}, false, nil).Maybe()
	host.KVStoreMock.On("SetWithTTL", scanRunningKey, []byte("1"), int64(scanRunningTTLSeconds)).Return(nil).Maybe()
	host.KVStoreMock.On("Delete", scanRunningKey).Return(nil).Maybe()
}

func TestOnInit_CreatesQueueAndSchedulesScan(t *testing.T) {
	resetMocks()

	host.TaskMock.On("CreateQueue", classifyQueue, host.QueueConfig{Concurrency: 2, MaxRetries: 3, BackoffMs: 60_000}).
		Return(nil).Once()
	host.TaskMock.On("CreateQueue", cleanupQueue, host.QueueConfig{Concurrency: 8, MaxRetries: 3, BackoffMs: 2_000}).
		Return(nil).Once()
	host.ConfigMock.On("Get", "cron").Return("0 3 * * *", true).Once()
	host.SchedulerMock.On("ScheduleRecurring", "0 3 * * *", "", scanScheduleID).
		Return(scanScheduleID, nil).Once()

	err := (&plugin{}).OnInit()

	require.NoError(t, err)
	host.TaskMock.AssertExpectations(t)
	host.SchedulerMock.AssertExpectations(t)
}

func TestOnInit_UsesConfiguredConcurrency(t *testing.T) {
	resetMocks()
	host.ConfigMock.ExpectedCalls, host.ConfigMock.Calls = nil, nil
	host.ConfigMock.On("GetInt", "classifyConcurrency").Return(int64(8), true).Once()

	host.TaskMock.On("CreateQueue", classifyQueue, host.QueueConfig{Concurrency: 8, MaxRetries: 3, BackoffMs: 60_000}).
		Return(nil).Once()
	host.TaskMock.On("CreateQueue", cleanupQueue, host.QueueConfig{Concurrency: 8, MaxRetries: 3, BackoffMs: 2_000}).
		Return(nil).Once()
	host.ConfigMock.On("Get", "cron").Return("0 3 * * *", true).Once()
	host.SchedulerMock.On("ScheduleRecurring", "0 3 * * *", "", scanScheduleID).
		Return(scanScheduleID, nil).Once()

	err := (&plugin{}).OnInit()

	require.NoError(t, err)
	host.TaskMock.AssertExpectations(t)
}

func TestOnInit_PropagatesScheduleError(t *testing.T) {
	resetMocks()

	host.TaskMock.On("CreateQueue", classifyQueue, host.QueueConfig{Concurrency: 2, MaxRetries: 3, BackoffMs: 60_000}).
		Return(nil).Once()
	host.TaskMock.On("CreateQueue", cleanupQueue, host.QueueConfig{Concurrency: 8, MaxRetries: 3, BackoffMs: 2_000}).
		Return(nil).Once()
	host.ConfigMock.On("Get", "cron").Return("", false).Once()
	host.SchedulerMock.On("ScheduleRecurring", defaultCron, "", scanScheduleID).
		Return("", errors.New("scheduler unavailable")).Once()

	err := (&plugin{}).OnInit()

	require.Error(t, err)
}

func TestRunScan_SkipsTaggedTracksAndBatchesTheRest(t *testing.T) {
	resetMocks()

	host.ConfigMock.On("Get", "libraryUser").Return("admin", true).Once()
	host.ConfigMock.On("GetInt", "batchSize").Return(int64(2), true).Once()
	host.ConfigMock.On("GetInt", "maxTracksPerRun").Return(int64(3), true).Once()
	host.KVStoreMock.On("Get", offsetKey).Return([]byte{}, false, nil).Once()

	searchResp := `{"subsonic-response":{"searchResult3":{"song":[
		{"id":"t1","title":"Song One","artist":"Artist A","album":"Album X"},
		{"id":"t2","title":"Song Two","artist":"Artist B","album":"Album Y"},
		{"id":"t3","title":"Song Three","artist":"Artist C","album":"Album Z"}
	]}}}`
	host.SubsonicAPIMock.On("Call", "search3?query=&songCount=3&songOffset=0&artistCount=0&albumCount=0&u=admin").
		Return(searchResp, nil).Once()

	host.SubsonicAPIMock.On("Call", "getUserTags?u=admin&id=t1").
		Return(`{"subsonic-response":{"userTags":{"tag":["mood:chill"]}}}`, nil).Once()
	host.SubsonicAPIMock.On("Call", "getUserTags?u=admin&id=t2").
		Return(`{"subsonic-response":{"userTags":{"tag":[]}}}`, nil).Once()
	host.SubsonicAPIMock.On("Call", "getUserTags?u=admin&id=t3").
		Return(`{"subsonic-response":{"userTags":{"tag":[]}}}`, nil).Once()

	host.TaskMock.On("Enqueue", classifyQueue, mock.MatchedBy(func(payload []byte) bool {
		var batch classifyBatch
		if err := json.Unmarshal(payload, &batch); err != nil {
			return false
		}
		if len(batch.Tracks) != 2 {
			return false
		}
		return batch.Tracks[0].ID == "t2" && batch.Tracks[1].ID == "t3"
	})).Return("task-1", nil).Once()

	host.KVStoreMock.On("Set", offsetKey, []byte("3")).Return(nil).Once()

	err := runScan()

	require.NoError(t, err)
	host.SubsonicAPIMock.AssertExpectations(t)
	host.TaskMock.AssertExpectations(t)
	host.KVStoreMock.AssertExpectations(t)
}

func TestOnTaskExecute_ClassifiesWithDefaultProviderAndWritesTags(t *testing.T) {
	resetMocks()

	host.ConfigMock.On("Get", "provider").Return("", false).Once()
	host.ConfigMock.On("Get", "apiKey").Return("test-key", true).Once()
	host.ConfigMock.On("Get", "model").Return("", false).Once()
	host.ConfigMock.On("Get", "tagCategories").Return("", false).Once()
	host.ConfigMock.On("Get", "libraryUser").Return("", false).Once()

	anthropicBody := `{"content":[{"type":"text","text":` +
		`"{\"t2\":[\"genre:rock\",\"mood:energetic\"],\"t3\":[\"language:english\"]}"}]}`
	host.HTTPMock.On("Send", mock.MatchedBy(func(req host.HTTPRequest) bool {
		if req.Method != "POST" || req.URL != anthropicAPIURL {
			return false
		}
		if req.Headers["x-api-key"] != "test-key" {
			return false
		}
		var body anthropicRequest
		if err := json.Unmarshal(req.Body, &body); err != nil {
			return false
		}
		return body.Model == defaultModel && len(body.Messages) == 1
	})).Return(&host.HTTPResponse{StatusCode: 200, Body: []byte(anthropicBody)}, nil).Once()

	host.SubsonicAPIMock.On("Call", "setUserTag?u=admin&id=t2&tag=genre%3Arock").Return("", nil).Once()
	host.SubsonicAPIMock.On("Call", "setUserTag?u=admin&id=t2&tag=mood%3Aenergetic").Return("", nil).Once()
	host.SubsonicAPIMock.On("Call", "setUserTag?u=admin&id=t3&tag=language%3Aenglish").Return("", nil).Once()

	payload, err := json.Marshal(classifyBatch{Tracks: []trackInfo{
		{ID: "t2", Title: "Song Two", Artist: "Artist B"},
		{ID: "t3", Title: "Song Three", Artist: "Artist C"},
	}})
	require.NoError(t, err)

	result, err := (&plugin{}).OnTaskExecute(taskworker.TaskExecuteRequest{
		QueueName: classifyQueue,
		TaskID:    "task-1",
		Payload:   payload,
		Attempt:   1,
	})

	require.NoError(t, err)
	require.Equal(t, "classified 2 track(s), wrote 3 tag(s)", result)
	host.HTTPMock.AssertExpectations(t)
	host.SubsonicAPIMock.AssertExpectations(t)
}

func TestOnTaskExecute_ErrorsWithoutAPIKey(t *testing.T) {
	resetMocks()

	host.ConfigMock.On("Get", "provider").Return("", false).Once()
	host.ConfigMock.On("Get", "apiKey").Return("", false).Once()

	payload, err := json.Marshal(classifyBatch{Tracks: []trackInfo{{ID: "t1"}}})
	require.NoError(t, err)

	_, err = (&plugin{}).OnTaskExecute(taskworker.TaskExecuteRequest{Payload: payload})

	require.Error(t, err)
	host.HTTPMock.AssertNotCalled(t, "Send", mock.Anything)
}

func TestOnAction_TestModel_Success(t *testing.T) {
	resetMocks()

	host.ConfigMock.On("Get", "provider").Return("", false).Once()
	host.ConfigMock.On("Get", "apiKey").Return("test-key", true).Once()
	host.ConfigMock.On("Get", "model").Return("", false).Once()
	host.ConfigMock.On("Get", "tagCategories").Return("", false).Once()

	anthropicBody := `{"content":[{"type":"text","text":"{\"test\":[\"genre:rock\"]}"}]}`
	host.HTTPMock.On("Send", mock.MatchedBy(func(req host.HTTPRequest) bool {
		return req.Method == "POST" && req.URL == anthropicAPIURL
	})).Return(&host.HTTPResponse{StatusCode: 200, Body: []byte(anthropicBody)}, nil).Once()

	result, err := (&plugin{}).OnAction(action.ActionRequest{Name: actionTestModel})

	require.NoError(t, err)
	require.Contains(t, result, "OK")
	require.Contains(t, result, "anthropic")
	host.HTTPMock.AssertExpectations(t)
	host.SubsonicAPIMock.AssertNotCalled(t, "Call", mock.Anything)
}

func TestOnAction_TestModel_ErrorsWithoutAPIKey(t *testing.T) {
	resetMocks()

	host.ConfigMock.On("Get", "provider").Return("", false).Once()
	host.ConfigMock.On("Get", "apiKey").Return("", false).Once()

	_, err := (&plugin{}).OnAction(action.ActionRequest{Name: actionTestModel})

	require.Error(t, err)
	host.HTTPMock.AssertNotCalled(t, "Send", mock.Anything)
}

func TestOnAction_TestModel_PropagatesClassifyError(t *testing.T) {
	resetMocks()

	host.ConfigMock.On("Get", "provider").Return("", false).Once()
	host.ConfigMock.On("Get", "apiKey").Return("test-key", true).Once()
	host.ConfigMock.On("Get", "model").Return("", false).Once()
	host.ConfigMock.On("Get", "tagCategories").Return("", false).Once()

	host.HTTPMock.On("Send", mock.Anything).
		Return(&host.HTTPResponse{StatusCode: 401, Body: []byte(`{"error":"unauthorized"}`)}, nil).Once()

	_, err := (&plugin{}).OnAction(action.ActionRequest{Name: actionTestModel})

	require.Error(t, err)
}

func TestOnAction_RemoveAllAITags_EnqueuesCleanupTask(t *testing.T) {
	resetMocks()

	host.TaskMock.On("Enqueue", cleanupQueue, mock.MatchedBy(func(payload []byte) bool {
		var task cleanupTask
		if err := json.Unmarshal(payload, &task); err != nil {
			return false
		}
		return task.Mode == cleanupRemoveOnly
	})).Return("task-1", nil).Once()

	result, err := (&plugin{}).OnAction(action.ActionRequest{Name: actionRemoveAllAITags})

	require.NoError(t, err)
	require.Contains(t, result, "background")
	host.TaskMock.AssertExpectations(t)
}

func TestOnAction_ForceRetagAll_EnqueuesCleanupTask(t *testing.T) {
	resetMocks()

	host.TaskMock.On("Enqueue", cleanupQueue, mock.MatchedBy(func(payload []byte) bool {
		var task cleanupTask
		if err := json.Unmarshal(payload, &task); err != nil {
			return false
		}
		return task.Mode == cleanupRetagAll
	})).Return("task-1", nil).Once()

	result, err := (&plugin{}).OnAction(action.ActionRequest{Name: actionForceRetagAll})

	require.NoError(t, err)
	require.Contains(t, result, "next scheduled scan")
	host.TaskMock.AssertExpectations(t)
}

func TestOnTaskExecute_Cleanup_RemovesAllAITagsWithoutResettingOffset(t *testing.T) {
	resetMocks()

	host.ConfigMock.On("Get", "libraryUser").Return("admin", true).Once()

	host.SubsonicAPIMock.On("Call", "getAllUserTags?u=admin").
		Return(`{"subsonic-response":{"userTags":{"tag":["genre:rock","mood:chill"]}}}`, nil).Once()
	host.SubsonicAPIMock.On("Call", "getSongsByUserTag?u=admin&tag=genre%3Arock").
		Return(`{"subsonic-response":{"songsByUserTag":{"song":[{"id":"t1"},{"id":"t2"}]}}}`, nil).Once()
	host.SubsonicAPIMock.On("Call", "getSongsByUserTag?u=admin&tag=mood%3Achill").
		Return(`{"subsonic-response":{"songsByUserTag":{"song":[{"id":"t3"}]}}}`, nil).Once()
	host.SubsonicAPIMock.On("Call", "removeUserTag?u=admin&id=t1&tag=genre%3Arock").Return("", nil).Once()
	host.SubsonicAPIMock.On("Call", "removeUserTag?u=admin&id=t2&tag=genre%3Arock").Return("", nil).Once()
	host.SubsonicAPIMock.On("Call", "removeUserTag?u=admin&id=t3&tag=mood%3Achill").Return("", nil).Once()

	payload, err := json.Marshal(cleanupTask{Mode: cleanupRemoveOnly})
	require.NoError(t, err)

	result, err := (&plugin{}).OnTaskExecute(taskworker.TaskExecuteRequest{
		QueueName: cleanupQueue,
		Payload:   payload,
	})

	require.NoError(t, err)
	require.Equal(t, "removed 3 AI tag(s)", result)
	host.SubsonicAPIMock.AssertExpectations(t)
	host.KVStoreMock.AssertNotCalled(t, "Set", mock.Anything, mock.Anything)
}

func TestOnTaskExecute_Cleanup_RetagAllAlsoResetsOffset(t *testing.T) {
	resetMocks()

	host.ConfigMock.On("Get", "libraryUser").Return("admin", true).Once()

	host.SubsonicAPIMock.On("Call", "getAllUserTags?u=admin").
		Return(`{"subsonic-response":{"userTags":{"tag":["genre:rock"]}}}`, nil).Once()
	host.SubsonicAPIMock.On("Call", "getSongsByUserTag?u=admin&tag=genre%3Arock").
		Return(`{"subsonic-response":{"songsByUserTag":{"song":[{"id":"t1"}]}}}`, nil).Once()
	host.SubsonicAPIMock.On("Call", "removeUserTag?u=admin&id=t1&tag=genre%3Arock").Return("", nil).Once()
	host.KVStoreMock.On("Set", offsetKey, []byte("0")).Return(nil).Once()

	payload, err := json.Marshal(cleanupTask{Mode: cleanupRetagAll})
	require.NoError(t, err)

	result, err := (&plugin{}).OnTaskExecute(taskworker.TaskExecuteRequest{
		QueueName: cleanupQueue,
		Payload:   payload,
	})

	require.NoError(t, err)
	require.Equal(t, "removed 1 AI tag(s), reset scan offset - next scheduled scan will reclassify the whole library", result)
	host.SubsonicAPIMock.AssertExpectations(t)
	host.KVStoreMock.AssertExpectations(t)
}

func TestOnTaskExecute_Cleanup_PropagatesRemovalError(t *testing.T) {
	resetMocks()

	host.ConfigMock.On("Get", "libraryUser").Return("admin", true).Once()
	host.SubsonicAPIMock.On("Call", "getAllUserTags?u=admin").
		Return("", errors.New("subsonic unavailable")).Once()

	payload, err := json.Marshal(cleanupTask{Mode: cleanupRemoveOnly})
	require.NoError(t, err)

	_, err = (&plugin{}).OnTaskExecute(taskworker.TaskExecuteRequest{
		QueueName: cleanupQueue,
		Payload:   payload,
	})

	require.Error(t, err)
	host.KVStoreMock.AssertNotCalled(t, "Set", mock.Anything, mock.Anything)
}

func TestOnAction_UnknownActionErrors(t *testing.T) {
	resetMocks()

	_, err := (&plugin{}).OnAction(action.ActionRequest{Name: "bogus"})

	require.Error(t, err)
}

func TestOnCallback_IgnoresOtherSchedules(t *testing.T) {
	resetMocks()

	err := (&plugin{}).OnCallback(scheduler.SchedulerCallbackRequest{ScheduleID: "some-other-schedule"})

	require.NoError(t, err)
	host.SubsonicAPIMock.AssertNotCalled(t, "Call", mock.Anything)
}

func TestRequestTimeoutMs(t *testing.T) {
	cases := []struct {
		name  string
		value int64
		set   bool
		want  int32
	}{
		{"unset uses default", 0, false, defaultRequestTimeoutSeconds * 1000},
		{"configured value", 45, true, 45_000},
		{"non-positive uses default", -5, true, defaultRequestTimeoutSeconds * 1000},
		{"capped at 600s", 5000, true, 600_000},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			host.ConfigMock.ExpectedCalls, host.ConfigMock.Calls = nil, nil
			host.ConfigMock.On("GetInt", "requestTimeoutSeconds").Return(tc.value, tc.set).Once()
			require.Equal(t, tc.want, requestTimeoutMs())
		})
	}
}

func TestOnAction_ClassifyNow_SchedulesOneTimeScan(t *testing.T) {
	resetMocks()

	host.SchedulerMock.On("ScheduleOneTime", int32(1), "", scanNowScheduleID).
		Return(scanNowScheduleID, nil).Once()

	result, err := (&plugin{}).OnAction(action.ActionRequest{Name: actionClassifyNow})

	require.NoError(t, err)
	require.Contains(t, result, "background")
	host.SchedulerMock.AssertExpectations(t)
	// The scan itself must not run inside the action request.
	host.SubsonicAPIMock.AssertNotCalled(t, "Call", mock.Anything)
	host.TaskMock.AssertNotCalled(t, "Enqueue", mock.Anything, mock.Anything)
}

func TestOnAction_ClassifyNow_PropagatesScheduleError(t *testing.T) {
	resetMocks()

	host.SchedulerMock.On("ScheduleOneTime", int32(1), "", scanNowScheduleID).
		Return("", errors.New("scheduler unavailable")).Once()

	_, err := (&plugin{}).OnAction(action.ActionRequest{Name: actionClassifyNow})

	require.ErrorContains(t, err, "scheduler unavailable")
}

// expectEmptyScan sets up a scan over an empty library: one search3 call that
// returns no songs, then the offset reset to 0.
func expectEmptyScan() {
	host.ConfigMock.On("Get", "libraryUser").Return("admin", true).Once()
	host.ConfigMock.On("GetInt", "batchSize").Return(int64(50), true).Once()
	host.ConfigMock.On("GetInt", "maxTracksPerRun").Return(int64(100), true).Once()
	host.KVStoreMock.On("Get", offsetKey).Return([]byte{}, false, nil).Once()
	host.SubsonicAPIMock.On("Call", "search3?query=&songCount=100&songOffset=0&artistCount=0&albumCount=0&u=admin").
		Return(`{"subsonic-response":{"searchResult3":{"song":[]}}}`, nil).Once()
	host.KVStoreMock.On("Set", offsetKey, []byte("0")).Return(nil).Once()
}

func TestOnCallback_RunsScanForBothScheduleIDs(t *testing.T) {
	for _, id := range []string{scanScheduleID, scanNowScheduleID} {
		t.Run(id, func(t *testing.T) {
			resetMocks()
			expectEmptyScan()

			err := (&plugin{}).OnCallback(scheduler.SchedulerCallbackRequest{ScheduleID: id})

			require.NoError(t, err)
			host.SubsonicAPIMock.AssertExpectations(t)
			host.KVStoreMock.AssertCalled(t, "SetWithTTL", scanRunningKey, []byte("1"), int64(scanRunningTTLSeconds))
			host.KVStoreMock.AssertCalled(t, "Delete", scanRunningKey)
		})
	}
}

func TestRunScan_SkipsWhenAnotherScanIsRunning(t *testing.T) {
	resetMocks()
	host.KVStoreMock.ExpectedCalls = nil
	host.KVStoreMock.On("Get", scanRunningKey).Return([]byte("1"), true, nil).Once()

	err := (&plugin{}).OnCallback(scheduler.SchedulerCallbackRequest{ScheduleID: scanNowScheduleID})

	require.NoError(t, err)
	host.SubsonicAPIMock.AssertNotCalled(t, "Call", mock.Anything)
	host.KVStoreMock.AssertNotCalled(t, "SetWithTTL", mock.Anything, mock.Anything, mock.Anything)
	host.KVStoreMock.AssertNotCalled(t, "Delete", mock.Anything)
}

func TestRunScan_ClearsRunningFlagWhenScanFails(t *testing.T) {
	resetMocks()
	host.ConfigMock.On("Get", "libraryUser").Return("admin", true).Once()
	host.ConfigMock.On("GetInt", "batchSize").Return(int64(50), true).Once()
	host.ConfigMock.On("GetInt", "maxTracksPerRun").Return(int64(100), true).Once()
	host.KVStoreMock.On("Get", offsetKey).Return([]byte{}, false, nil).Once()
	host.SubsonicAPIMock.On("Call", mock.Anything).Return("", errors.New("subsonic down")).Once()

	err := runScan()

	require.Error(t, err)
	host.KVStoreMock.AssertCalled(t, "Delete", scanRunningKey)
}

func TestOnTaskExecute_LogsWarningWhenBatchFailsLastAttempt(t *testing.T) {
	payload, _ := json.Marshal(classifyBatch{Tracks: []trackInfo{{ID: "t1"}, {ID: "t2"}}})
	for _, tc := range []struct {
		attempt int32
		warns   bool
	}{{classifyMaxRetries, false}, {classifyMaxRetries + 1, true}} {
		resetMocks()
		host.ConfigMock.On("Get", "provider").Return("", false).Maybe()
		host.ConfigMock.On("Get", "apiKey").Return("", false).Once()

		_, err := (&plugin{}).OnTaskExecute(taskworker.TaskExecuteRequest{
			QueueName: classifyQueue, Payload: payload, Attempt: tc.attempt,
		})

		require.Error(t, err)
		givingUp := mock.MatchedBy(func(msg string) bool {
			return strings.Contains(msg, "giving up on a batch of 2 track(s)")
		})
		if tc.warns {
			pdk.PDKMock.AssertCalled(t, "Log", pdk.LogWarn, givingUp)
		} else {
			pdk.PDKMock.AssertNotCalled(t, "Log", pdk.LogWarn, givingUp)
		}
	}
}
