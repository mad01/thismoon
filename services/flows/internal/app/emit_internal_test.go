package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mad01/thismoon/kit/notify"
	"github.com/mad01/thismoon/services/flows/internal/flow"
)

// TestRefusedStatusReadsNotifySend pins the text form of the error
// notify.Send returns for a refusal, which refusedStatus reads: a change
// to that text in kit/notify fails here, not as an emit retried for days.
func TestRefusedStatusReadsNotifySend(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		final  bool
	}{
		{http.StatusBadRequest, `{"error":"bad kind"}`, true},
		{http.StatusRequestEntityTooLarge, `{"error":"too big"}`, true},
		{http.StatusNotFound, ``, true},
		{http.StatusRequestTimeout, `{"error":"slow"}`, false},
		{http.StatusTooManyRequests, `{"error":"later"}`, false},
		{http.StatusServiceUnavailable, `{"error":"down"}`, false},
		{http.StatusInternalServerError, `{"error":"disk full"}`, false},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(tc.body))
		}))
		err := notify.Send(context.Background(), srv.URL, notify.Event{Source: "demo", Title: "t"})
		srv.Close()
		status, ok := refusedStatus(err)
		if !ok || status != tc.status {
			t.Errorf("refusedStatus(%v) = %d, %v; want %d, true", err, status, ok, tc.status)
		}
		if got := finalRefusal(status); got != tc.final {
			t.Errorf("finalRefusal(%d) = %v, want %v", status, got, tc.final)
		}
	}
	for _, err := range []error{
		nil,
		errors.New("notify: post event: connection refused"),
		errors.New("notify: events service returned 4xx"),
		errors.New("notify: events service returned 4130: x"),
	} {
		if status, ok := refusedStatus(err); ok {
			t.Errorf("refusedStatus(%v) = %d, true; want false", err, status)
		}
	}
}

// TestEmitDataCap: data at the cap is sent whole; one byte over it leaves
// the step results out.
func TestEmitDataCap(t *testing.T) {
	envelope, err := json.Marshal(emitData{
		Run: "demo.k1", Workflow: "demo",
		Steps: map[string]json.RawMessage{"s": json.RawMessage(`""`)},
	})
	if err != nil {
		t.Fatal(err)
	}
	fill := maxEmitData - len(envelope) // the string that takes the data to the cap
	for _, tc := range []struct {
		fill     int
		leftOut  bool
		contains string
	}{
		{fill, false, `"steps":{"s":"aaa`},
		{fill + 1, true, `"steps_left_out":true`},
	} {
		result, err := json.Marshal(strings.Repeat("a", tc.fill))
		if err != nil {
			t.Fatal(err)
		}
		state := flow.State{
			Run: "demo.k1", Workflow: "demo", Input: json.RawMessage(`{"in":1}`),
			Steps: map[string]json.RawMessage{"s": result},
		}
		data, err := emitDataOf(state)
		if err != nil {
			t.Fatal(err)
		}
		if tc.leftOut == (len(data) > 200) || !strings.Contains(string(data), tc.contains) {
			t.Errorf("fill %d: data of %d bytes, %.60s...; want steps left out: %v",
				tc.fill, len(data), data, tc.leftOut)
		}
		if strings.Contains(string(data), `"input"`) {
			t.Errorf("fill %d: data holds the input", tc.fill)
		}
		if !tc.leftOut && len(data) != maxEmitData {
			t.Errorf(
				"fill %d: data of %d bytes, want exactly the cap %d",
				tc.fill,
				len(data),
				maxEmitData,
			)
		}
	}
}
