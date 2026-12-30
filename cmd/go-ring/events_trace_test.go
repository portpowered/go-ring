package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/portpowered/go-ring/pkg/ring"
)

const syntheticMotionMessage = `{"data":{` +
	`"android_config":"{\"category\":\"com.ring.pn.live-event.motion\",\"body\":\"Motion at Private Garden\"}",` +
	`"data":"{\"device\":{\"id\":1000,\"name\":\"Private Garden\"},` +
	`\"event\":{\"ding\":{\"id\":\"77\",\"created_at\":\"2024-08-29T15:33:41Z\"}}}"}}`

func syntheticPushCredentials(t *testing.T) []byte {
	t.Helper()

	path := filepath.Join("..", "..", "tests", "replay", "fixtures", "mcs", "synthetic", "fcm-ring-event.json")

	data, err := os.ReadFile(path) // #nosec G304 -- fixed synthetic fixture.
	if err != nil {
		t.Fatal(err)
	}

	var transcript struct {
		Credentials json.RawMessage `json:"credentials"`
	}

	err = json.Unmarshal(data, &transcript)
	if err != nil {
		t.Fatal(err)
	}

	return transcript.Credentials
}

func replayPushEvents(events ...ring.FCMEvent) ring.FCMSource {
	return func(context.Context, json.RawMessage) (<-chan ring.FCMEvent, error) {
		stream := make(chan ring.FCMEvent, len(events))
		for _, event := range events {
			stream <- event
		}

		close(stream)

		return stream, nil
	}
}

func pushEvent(kind ring.FCMEventKind, data string) ring.FCMEvent {
	return ring.FCMEvent{
		Kind: kind, Token: "", DeviceID: "", Action: "", EventID: "", OccurredAt: time.Time{},
		Credentials: nil, Data: json.RawMessage(data), Err: nil,
	}
}

func assertOrdered(t *testing.T, output string, parts ...string) {
	t.Helper()

	rest := output

	for _, part := range parts {
		_, after, found := strings.Cut(rest, part)
		if !found {
			t.Fatalf("output lacks %q in order:\n%s", part, output)
		}

		rest = after
	}
}

func TestEventsTraceReportsEveryStepAndTheMessage(t *testing.T) {
	t.Parallel()

	store, transport := newCLIEventStore(t, replayPushEvents(
		pushEvent(ring.PushConnected, ""),
		pushEvent(ring.PushMessage, "\n"+strings.Replace(syntheticMotionMessage, "{", "{\n", 1)),
	),
		filepath.Join("fcm", "checkin-existing"),
		"ring-session-register", "ring-push-register", "ring-push-motion-subscribe",
	)

	err := os.WriteFile(filepath.Join(filepath.Dir(store.path), "push.json"), syntheticPushCredentials(t), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	rawPath := filepath.Join(t.TempDir(), "messages.jsonl")

	var output bytes.Buffer

	err = eventsCommand(t.Context(), store, []string{"trace", "1000", "--duration", "5s", "--raw", rawPath}, &output)
	if err != nil {
		t.Fatalf("trace: %v\n%s", err, output.String())
	}

	assertOrdered(t, output.String(),
		"Google receiver: kept the saved receiver", "Ring session: accepted",
		"Ring push token: accepted", "Ring motion subscription: accepted",
		"Ring ding subscription: skipped", "Google connection: connected",
		"Message: action=motion device=1000 id=77 time=2024-08-29T15:33:41Z delay=", "[complete]",
		"data.data.event.ding.created_at", "Stopped after 1 message(s)",
	)

	for _, private := range []string{"Private Garden", "synthetic-fcm-token", "synthetic-access-token"} {
		if strings.Contains(output.String(), private) {
			t.Fatalf("trace output exposed %q", private)
		}
	}

	err = transport.AssertConsumed()
	if err != nil {
		t.Fatal(err)
	}

	var decoded bytes.Buffer

	err = eventsCommand(t.Context(), store, []string{"decode", rawPath}, &decoded)
	if err != nil {
		t.Fatal(err)
	}

	assertOrdered(t, decoded.String(), "Message: action=motion device=1000 id=77 time=2024-08-29T15:33:41Z [complete]")

	err = eventsCommand(t.Context(), store, []string{"trace", "1000", "--raw", rawPath}, io.Discard)
	if !errors.Is(err, os.ErrExist) {
		t.Fatalf("trace over an existing message file = %v, want a refusal", err)
	}
}

func TestEventsTraceNamesTheStepThatFailed(t *testing.T) {
	t.Parallel()

	store, transport := newCLIEventStore(t, replayPushEvents(),
		filepath.Join("fcm", "checkin-existing"), "ring-push-register-failure")

	err := os.WriteFile(filepath.Join(filepath.Dir(store.path), "push.json"), syntheticPushCredentials(t), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	var output bytes.Buffer

	err = eventsCommand(t.Context(), store, []string{"trace", "1000", "--session=false"}, &output)
	if err == nil || !strings.Contains(err.Error(), "Ring push token") {
		t.Fatalf("trace error = %v, want the failed step", err)
	}

	assertOrdered(t, output.String(), "Ring session: skipped", "Ring push token: failed after")

	if strings.Contains(output.String(), "subscription") {
		t.Fatalf("trace continued after a failed step:\n%s", output.String())
	}

	err = transport.AssertConsumed()
	if err != nil {
		t.Fatal(err)
	}
}

func TestDescribeMessageNamesWhatIsMissing(t *testing.T) {
	t.Parallel()

	received := time.Date(2024, time.August, 29, 15, 33, 43, 0, time.UTC)

	for name, test := range map[string]struct {
		data, watched string
		want          []string
	}{
		"other device": {syntheticMotionMessage, "2000", []string{"delay=2s", "[not the watched device]"}},
		"unknown message": {`{"data":{"surprise":true}}`, "1000", []string{
			"[no action, no device, no event ID, no time]", "fields: data.surprise",
		}},
		"no object": {`"text"`, "1000", []string{"(not a JSON object)"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := describeMessage(ring.ParseFCMNotification(json.RawMessage(test.data)), test.watched, received)
			assertOrdered(t, got, test.want...)
		})
	}
}

func TestEventsTraceRejectsUnusableOptions(t *testing.T) {
	t.Parallel()

	for _, args := range [][]string{
		{"trace"}, {"trace", "--fresh"}, {"trace", "1000", "extra"}, {"trace", "1000", "--duration", "0s"},
		{"trace", "1000", "--motion=false"}, {"decode"},
	} {
		err := eventsCommand(t.Context(), tokenStore{path: "", clientOptions: nil}, args, io.Discard)
		if err == nil {
			t.Fatalf("%v was accepted", args)
		}
	}
}

func TestEventsTraceFailsWithoutAMessageConnection(t *testing.T) {
	t.Parallel()

	refused := pushEvent(ring.PushRejected, "")
	refused.Err = commandError("synthetic refusal")
	broken := pushEvent(ring.PushRetry, "")
	broken.Err = commandError("synthetic outage")

	for name, test := range map[string]struct {
		event ring.FCMEvent
		want  string
	}{
		"rejected":     {refused, "--fresh"},
		"never opened": {broken, "never opened"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			store, _ := newCLIEventStore(t, replayPushEvents(test.event),
				filepath.Join("fcm", "checkin-existing"), "ring-push-register", "ring-push-motion-subscribe")

			err := os.WriteFile(filepath.Join(filepath.Dir(store.path), "push.json"), syntheticPushCredentials(t), 0o600)
			if err != nil {
				t.Fatal(err)
			}

			rawPath := filepath.Join(t.TempDir(), "messages.jsonl")

			err = eventsCommand(t.Context(), store, []string{"trace", "1000", "--session=false", "--raw", rawPath}, io.Discard)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("trace error = %v, want %q", err, test.want)
			}

			_, err = os.Stat(rawPath)
			if !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("a trace without messages left its file behind: %v", err)
			}
		})
	}
}
