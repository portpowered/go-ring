package pushreceiver_test

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/portpowered/go-ring/internal/ringerrors"
	pushreceiver "github.com/portpowered/go-ring/third_party/go-push-receiver"
	checkin "github.com/portpowered/go-ring/third_party/go-push-receiver/pb/checkin"
	pb "github.com/portpowered/go-ring/third_party/go-push-receiver/pb/mcs"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
)

const (
	mcsVersionByte      = 41
	mcsPingTag          = 0
	mcsLoginResponseTag = 3
	reconnectSessions   = 3
)

type acceptedCheckIn struct{}

func (acceptedCheckIn) Do(request *http.Request) (*http.Response, error) {
	//nolint:exhaustruct // Acceptance is the only required field of a check-in response.
	response, err := proto.Marshal(&checkin.AndroidCheckinResponse{StatsOk: proto.Bool(true)})
	if err != nil {
		return nil, ringerrors.NewBadRequestError("encode synthetic check-in", err)
	}

	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body:       io.NopCloser(bytes.NewReader(response)),
		Request:    request,
	}, nil
}

// Each session ends right after a ping, which leaves its heartbeat and its reader
// active. Run with the race detector: neither may outlive its session.
func TestReconnectEndsTheWorkersOfTheLastSession(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	dial := func(context.Context, string, string) (net.Conn, error) {
		client, server := net.Pipe()

		go serveShortSession(t, server)

		return client, nil
	}

	client := pushreceiver.New(
		&pushreceiver.Config{ApiKey: "", ProjectID: "", AppID: "", VapidKey: ""},
		pushreceiver.WithCreds(syntheticCredentials()),
		pushreceiver.WithHTTPClient(acceptedCheckIn{}),
		pushreceiver.WithMCSDialContext(dial),
		pushreceiver.WithBackoff(pushreceiver.NewBackoff(time.Millisecond, time.Millisecond)),
	)

	go client.Subscribe(ctx)

	connected := 0

	for event := range client.Events {
		if _, ok := event.(*pushreceiver.ConnectedEvent); ok {
			connected++
		}

		if connected == reconnectSessions {
			cancel()
		}
	}

	require.GreaterOrEqual(t, connected, reconnectSessions)
}

func serveShortSession(t *testing.T, server net.Conn) {
	t.Helper()

	defer func() { _ = server.Close() }()

	go func() { _, _ = io.Copy(io.Discard, server) }()

	//nolint:exhaustruct // Optional login response fields are not needed by the receiver.
	login, err := proto.Marshal(&pb.LoginResponse{Id: proto.String("synthetic")})
	if err != nil {
		t.Errorf("encode login response: %v", err)

		return
	}

	frame := protowire.AppendVarint([]byte{mcsVersionByte, mcsLoginResponseTag}, uint64(len(login)))
	frame = append(frame, login...)
	frame = append(frame, mcsPingTag, 0)

	// The receiver may already have ended the session.
	_, _ = server.Write(frame)
}

func syntheticCredentials() *pushreceiver.FCMCredentials {
	//nolint:exhaustruct // The session exchanges no encrypted message, so it needs no keys.
	return &pushreceiver.FCMCredentials{AndroidID: 12345, SecurityToken: 67890, Token: "synthetic-token"}
}
