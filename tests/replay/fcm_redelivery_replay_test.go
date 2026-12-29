package replay_test

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/portpowered/go-ring/internal/protocol"
	"github.com/portpowered/go-ring/internal/ringerrors"
	"github.com/portpowered/go-ring/internal/testkit/replay"
	pushreceiver "github.com/portpowered/go-ring/third_party/go-push-receiver"
	mcsPB "github.com/portpowered/go-ring/third_party/go-push-receiver/pb/mcs"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// closeSignalConn reports when the receiver ends a connection.
type closeSignalConn struct {
	net.Conn

	once   *sync.Once
	closed chan struct{}
}

func (connection closeSignalConn) Close() error {
	connection.once.Do(func() { close(connection.closed) })

	err := connection.Conn.Close()
	if err != nil {
		return ringerrors.NewConnectionError("close synthetic MCS connection", err)
	}

	return nil
}

// The consumer reads nothing during the first connection, so the message waits
// for room when that connection ends. Google then repeats only what the next
// login does not list.
func TestUndeliveredMessageIsNotReportedAsReceived(t *testing.T) {
	t.Parallel()

	message := loadReplayDataMessage(t)
	peer := startRedeliveringPeer(t, message)

	select {
	case <-peer.firstClosed:
	case <-peer.ctx.Done():
		t.Fatal("the first connection did not end")
	}

	delivered, reconnected := 0, false

	for event := range peer.client.Events {
		if received, ok := event.(*pushreceiver.MessageEvent); ok {
			require.Equal(t, message.GetPersistentId(), received.PersistentID)

			delivered++
		}

		select {
		case <-peer.secondLogin:
			reconnected = true
		default:
		}

		if delivered > 0 && reconnected {
			break
		}
	}

	require.Equal(t, 1, delivered, "the message must arrive once")
}

// A message that cannot be decrypted is listed, or Google would repeat it forever.
func TestUnreadableMessageIsReportedAsReceived(t *testing.T) {
	t.Parallel()

	message := loadReplayDataMessage(t)
	message.RawData = []byte("unreadable")
	peer := startRedeliveringPeer(t, message)

	go func() {
		for event := range peer.client.Events {
			if _, ok := event.(*pushreceiver.MessageEvent); ok {
				t.Error("an unreadable message was delivered")
			}
		}
	}()

	select {
	case listed := <-peer.secondLogin:
		require.Equal(t, []string{message.GetPersistentId()}, listed)
	case <-peer.ctx.Done():
		t.Fatal("the receiver did not reconnect")
	}
}

type redeliveringPeer struct {
	//nolint:containedctx // The test waits on the same deadline as the receiver.
	ctx         context.Context
	client      *pushreceiver.Client
	login       fcmReplayLoginTranscript
	firstClosed chan struct{}
	secondLogin chan []string
}

// startRedeliveringPeer sends message on every connection whose login does not
// list it, and ends the first connection right after.
func startRedeliveringPeer(t *testing.T, message *mcsPB.DataMessageStanza) *redeliveringPeer {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), fcmReplayTimeout)
	t.Cleanup(cancel)

	peer := &redeliveringPeer{
		ctx: ctx, client: nil, login: loadFCMReplayLoginTranscript(t),
		firstClosed: make(chan struct{}), secondLogin: make(chan []string, 1),
	}
	dials := 0
	dial := func(context.Context, string, string) (net.Conn, error) {
		client, server := net.Pipe()
		dials++

		go peer.serve(t, server, message, dials)

		if dials > 1 {
			return client, nil
		}

		return closeSignalConn{Conn: client, once: new(sync.Once), closed: peer.firstClosed}, nil
	}

	var credentials pushreceiver.FCMCredentials

	require.NoError(t, json.Unmarshal(loadFCMRingEventTranscript(t).Credentials, &credentials))

	checkIns := &http.Client{
		Transport: replay.NewTransport(loadFCMExchanges(t, "checkin-existing", "checkin-existing")...),
	}
	peer.client = pushreceiver.New(
		&pushreceiver.Config{ApiKey: "", ProjectID: "", AppID: "", VapidKey: ""},
		pushreceiver.WithCreds(&credentials),
		pushreceiver.WithHTTPClient(checkIns),
		pushreceiver.WithMCSDialContext(dial),
		pushreceiver.WithBackoff(pushreceiver.NewBackoff(time.Millisecond, time.Millisecond)),
		pushreceiver.WithHeartbeat(
			pushreceiver.WithClientInterval(time.Millisecond),
			pushreceiver.WithDeadmanTimeout(time.Minute),
		),
		// Room for the connected event only.
		pushreceiver.WithEvents(make(chan pushreceiver.Event, 1)),
	)

	go peer.client.Subscribe(ctx)

	return peer
}

func (peer *redeliveringPeer) serve(t *testing.T, server net.Conn, message *mcsPB.DataMessageStanza, connection int) {
	t.Helper()

	defer func() { _ = server.Close() }()

	version, _, payload, err := readReplayMCSFrame(server, true)
	if err != nil {
		return // The test ended.
	}

	var login mcsPB.LoginRequest

	err = proto.Unmarshal(payload, &login)
	if err != nil {
		t.Errorf("decode login: %v", err)

		return
	}

	go func() { _, _ = io.Copy(io.Discard, server) }()

	if connection == 2 {
		peer.secondLogin <- login.GetReceivedPersistentId()
	}

	response, err := replayMCSLoginResponse(peer.login)
	if err != nil {
		t.Errorf("encode login response: %v", err)

		return
	}

	encoded, err := proto.Marshal(message)
	if err != nil {
		t.Errorf("encode message: %v", err)

		return
	}

	_ = writeReplayMCSFrame(server, version, peer.login.Server.Tag, response)

	if !slices.Contains(login.GetReceivedPersistentId(), message.GetPersistentId()) {
		_ = writeReplayMCSFrame(server, 0, protocol.MCSDataMessageStanzaTag, encoded)
	}

	if connection == 1 {
		return
	}

	<-peer.ctx.Done()
}

func loadReplayDataMessage(t *testing.T) *mcsPB.DataMessageStanza {
	t.Helper()

	message := new(mcsPB.DataMessageStanza)
	require.NoError(t, protojson.Unmarshal(loadFCMRingEventTranscript(t).ServerMessage.Payload, message))
	require.NotEmpty(t, message.GetPersistentId())

	return message
}
