package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/portpowered/go-ring/pkg/ring"
)

const (
	defaultTraceDuration = 10 * time.Minute
	maxSavedMessageBytes = 1 << 20
	traceTimeFormat      = "15:04:05.000"
)

type traceOptions struct {
	deviceID string
	duration time.Duration
	ding     bool
	motion   bool
	session  bool
	fresh    bool
	rawPath  string
}

// eventsTraceCommand runs each step of push delivery on its own and reports it, so a missing event
// can be placed at Google, at Ring, on the connection or in the parser. It takes the same path as a
// server that registers in one process and listens in another.
func eventsTraceCommand(ctx context.Context, store tokenStore, args []string, out io.Writer) error {
	options, err := parseTraceOptions(args)
	if err != nil {
		return err
	}

	raw := io.Discard

	if options.rawPath != "" {
		file, openErr := createPrivateFile(options.rawPath)
		if openErr != nil {
			return openErr
		}

		defer closeMessageFile(file)

		raw = file
	}

	traceCtx, stop := signal.NotifyContext(ctx, os.Interrupt)
	defer stop()

	return withClient(traceCtx, store, func(client *ring.Client, auth ring.AuthContext) error {
		trace := eventTrace{
			client:          client,
			auth:            auth,
			options:         options,
			credentialsPath: filepath.Join(filepath.Dir(store.path), "push.json"),
			out:             out,
			raw:             raw,
		}

		return trace.run(traceCtx)
	})
}

func parseTraceOptions(args []string) (traceOptions, error) {
	var options traceOptions

	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return options, commandError("events trace requires a device ID")
	}

	options.deviceID = args[0]

	flags := flag.NewFlagSet("events trace", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.DurationVar(&options.duration, "duration", defaultTraceDuration, "time to listen")
	flags.BoolVar(&options.ding, "ding", false, "subscribe to ding events")
	flags.BoolVar(&options.motion, "motion", true, "subscribe to motion events")
	flags.BoolVar(&options.session, "session", true, "register the Ring session again before the push token")
	flags.BoolVar(&options.fresh, "fresh", false, "ignore saved push credentials and register a new receiver")
	flags.StringVar(&options.rawPath, "raw", "", "new file for the full messages")

	err := flags.Parse(args[1:])
	if err != nil {
		return options, wrapCommandError("parse event trace flags", err)
	}

	if flags.NArg() != 0 || options.duration <= 0 || (!options.ding && !options.motion) {
		return options, commandError("events trace takes one device ID, a positive --duration and --ding or --motion")
	}

	return options, nil
}

// createPrivateFile refuses to overwrite, because messages can name a home and its cameras.
func createPrivateFile(path string) (*os.File, error) {
	// #nosec G304 -- User-selected path.
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, privateFileMode)
	if err != nil {
		return nil, wrapCommandError("create message file", err)
	}

	err = restrictTokenFile(path)
	if err != nil {
		_ = file.Close()

		return nil, wrapCommandError("set message file permissions", err)
	}

	return file, nil
}

// closeMessageFile removes a file without messages, so the next run can use the same name.
func closeMessageFile(file *os.File) {
	info, err := file.Stat()
	_ = file.Close()

	if err == nil && info.Size() == 0 {
		_ = os.Remove(file.Name())
	}
}

type eventTrace struct {
	client          *ring.Client
	auth            ring.AuthContext
	options         traceOptions
	credentialsPath string
	out             io.Writer
	raw             io.Writer
}

func (t eventTrace) run(ctx context.Context) error {
	receiver, err := t.register(ctx)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, t.options.duration)
	defer cancel()

	connection, err := t.client.ListenPush(ctx, ring.ListenPushRequest{Credentials: receiver.Credentials})
	if err != nil {
		return wrapCommandError("listen", err)
	}

	defer func() { _ = connection.Close() }()

	return t.listen(ctx, connection.Events())
}

func (t eventTrace) register(ctx context.Context) (*ring.PushReceiver, error) {
	var receiver *ring.PushReceiver

	saved, err := t.savedCredentials()
	if err != nil {
		return nil, err
	}

	err = t.step("Google receiver", func() (string, error) {
		var registerErr error

		receiver, registerErr = t.client.RegisterPushReceiver(ctx, ring.RegisterPushReceiverRequest{Credentials: saved})
		if registerErr != nil {
			return "", wrapCommandError("register receiver", registerErr)
		}

		result := "new receiver"
		if receiverToken(saved) == receiver.Token {
			result = "kept the saved receiver"
		}

		return result, savePushCredentials(t.credentialsPath, receiver.Credentials)
	})
	if err != nil {
		return nil, err
	}

	device := ring.DeviceIDRequest{Auth: t.auth, DeviceID: t.options.deviceID}

	for _, item := range []struct {
		name    string
		enabled bool
		call    func() error
	}{
		{"Ring session", t.options.session, func() error {
			return t.client.RegisterSession(ctx, ring.RegisterSessionRequest{Auth: t.auth})
		}},
		{"Ring push token", true, func() error {
			return t.client.RegisterPushDevice(ctx, ring.RegisterPushDeviceRequest{Auth: t.auth, Token: receiver.Token})
		}},
		{"Ring motion subscription", t.options.motion, func() error { return t.client.SubscribeDeviceMotion(ctx, device) }},
		{"Ring ding subscription", t.options.ding, func() error { return t.client.SubscribeDeviceDing(ctx, device) }},
	} {
		if !item.enabled {
			t.reportf("%s: skipped", item.name)

			continue
		}

		err = t.step(item.name, func() (string, error) { return "accepted", item.call() })
		if err != nil {
			return nil, err
		}
	}

	return receiver, nil
}

func (t eventTrace) savedCredentials() (json.RawMessage, error) {
	if t.options.fresh {
		return nil, nil
	}

	saved, err := os.ReadFile(t.credentialsPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, wrapCommandError("read FCM credentials", err)
	}

	return saved, nil
}

func receiverToken(credentials json.RawMessage) string {
	var saved struct {
		Token string `json:"token"`
	}

	_ = json.Unmarshal(credentials, &saved)

	return saved.Token
}

func (t eventTrace) step(name string, call func() (string, error)) error {
	started := time.Now()
	result, err := call()
	elapsed := time.Since(started).Round(time.Millisecond)

	if err != nil {
		t.reportf("%s: failed after %s: %v", name, elapsed, err)

		return wrapCommandError(name, err)
	}

	t.reportf("%s: %s (%s)", name, result, elapsed)

	return nil
}

func (t eventTrace) listen(ctx context.Context, events <-chan ring.FCMEvent) error {
	messages, connected := 0, false

	for {
		event, open := nextEvent(ctx, events)
		if !open {
			t.reportf("Stopped after %d message(s)", messages)

			if !connected {
				return commandError("the message connection to Google never opened")
			}

			return nil
		}

		switch event.Kind {
		case ring.PushMessage:
			messages++

			t.reportf("%s", describeMessage(event, t.options.deviceID, time.Now()))

			err := t.saveMessage(event.Data)
			if err != nil {
				return err
			}
		case ring.PushRejected:
			t.reportf("Google connection: rejected: %v", event.Err)

			return wrapCommandError("Google rejected the receiver; run again with --fresh", event.Err)
		case ring.PushRetry:
			// A message that cannot be decrypted also arrives here.
			t.reportf("Google connection: lost or unreadable message, will retry: %v", event.Err)
		case ring.PushConnected, ring.PushClosed, ring.PushRegistered, ring.PushCredentials:
			connected = connected || event.Kind == ring.PushConnected
			t.reportf("Google connection: %s", event.Kind)
		}
	}
}

func nextEvent(ctx context.Context, events <-chan ring.FCMEvent) (ring.FCMEvent, bool) {
	select {
	case <-ctx.Done():
		var none ring.FCMEvent

		return none, false
	case event, open := <-events:
		return event, open
	}
}

// saveMessage writes one line, which events decode reads back.
func (t eventTrace) saveMessage(data json.RawMessage) error {
	var line bytes.Buffer

	err := json.Compact(&line, data)
	if err != nil {
		line.Reset()
		line.Write(bytes.ReplaceAll(data, []byte("\n"), []byte(" ")))
	}

	_, err = fmt.Fprintln(t.raw, line.String())
	if err != nil {
		return wrapCommandError("save message", err)
	}

	return nil
}

func (t eventTrace) reportf(format string, values ...any) {
	_, _ = fmt.Fprintf(t.out, time.Now().Format(traceTimeFormat)+" "+format+"\n", values...)
}

// eventsDecodeCommand parses messages that events trace saved, without a network connection.
func eventsDecodeCommand(args []string, out io.Writer) error {
	if len(args) != 1 {
		return commandError("events decode requires a file from events trace --raw")
	}

	file, err := os.Open(args[0]) // #nosec G304 -- User-selected path.
	if err != nil {
		return wrapCommandError("open message file", err)
	}

	defer func() { _ = file.Close() }()

	lines := bufio.NewScanner(file)
	lines.Buffer(nil, maxSavedMessageBytes)

	for lines.Scan() {
		if len(bytes.TrimSpace(lines.Bytes())) == 0 {
			continue
		}

		event := ring.ParseFCMNotification(slices.Clone(lines.Bytes()))
		_, _ = fmt.Fprintln(out, describeMessage(event, "", time.Time{}))
	}

	err = lines.Err()
	if err != nil {
		return wrapCommandError("read message file", err)
	}

	return nil
}

// describeMessage reports what the library read from a message, what it could not read, and the
// message's field names. It leaves out other values, which can name a home and its people. An empty
// watched device or a zero time skips the comparison with it.
func describeMessage(event ring.FCMEvent, watched string, received time.Time) string {
	occurred, delay := "", ""

	if !event.OccurredAt.IsZero() {
		occurred = event.OccurredAt.UTC().Format(time.RFC3339Nano)

		if !received.IsZero() {
			delay = " delay=" + received.Sub(event.OccurredAt).Round(time.Millisecond).String()
		}
	}

	var problems []string

	for _, field := range []struct{ name, value string }{
		{"action", string(event.Action)}, {"device", event.DeviceID}, {"event ID", event.EventID}, {"time", occurred},
	} {
		if field.value == "" {
			problems = append(problems, "no "+field.name)
		}
	}

	if watched != "" && event.DeviceID != "" && event.DeviceID != watched {
		problems = append(problems, "not the watched device")
	}

	verdict := "complete"
	if len(problems) > 0 {
		verdict = strings.Join(problems, ", ")
	}

	return fmt.Sprintf("Message: action=%s device=%s id=%s time=%s%s [%s]\n  fields: %s",
		event.Action, event.DeviceID, event.EventID, occurred, delay, verdict, strings.Join(fieldNames("", event.Data), " "))
}

// fieldNames lists the paths of a message's fields. Ring sends some objects as JSON text inside a
// string, so it opens those too.
func fieldNames(path string, raw json.RawMessage) []string {
	var text string
	if json.Unmarshal(raw, &text) == nil && strings.HasPrefix(strings.TrimSpace(text), "{") && json.Valid([]byte(text)) {
		raw = json.RawMessage(text)
	}

	var object map[string]json.RawMessage
	if json.Unmarshal(raw, &object) != nil || len(object) == 0 {
		if path == "" {
			return []string{"(not a JSON object)"}
		}

		return []string{path}
	}

	names := make([]string, 0, len(object))

	for name, value := range object {
		names = append(names, fieldNames(strings.TrimPrefix(path+"."+name, "."), value)...)
	}

	slices.Sort(names)

	return names
}
