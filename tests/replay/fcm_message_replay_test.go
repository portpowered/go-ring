package replay_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/portpowered/go-ring/pkg/ring"
	"github.com/stretchr/testify/require"
)

func TestFCMNotificationShapes(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name, deviceID string
		action         ring.PushAction
	}{
		{"motion", "709739068", ring.PushActionMotion},
		{"intercom-unlocked", "1000", ring.PushAction("intercom_unlock")},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			data, err := os.ReadFile(filepath.Join("fixtures", "push", test.name+".json"))
			require.NoError(t, err)

			event := ring.ParseFCMNotification(data)
			require.Equal(t, ring.PushMessage, event.Kind)
			require.Equal(t, test.deviceID, event.DeviceID)
			require.Equal(t, test.action, event.Action)
			require.JSONEq(t, string(data), string(event.Data))
		})
	}
}

func TestFCMLiveEventsCarryActionIdentityAndTime(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name, deviceID, eventID string
		action                  ring.PushAction
		occurredAt              time.Time
	}{
		{"live-ding", "1001", "9000000000000000001", ring.PushActionDing, time.UnixMilli(1767323045250)},
		{"live-motion", "1002", "9000000000000000002", ring.PushActionMotion, time.UnixMilli(1767323045251)},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			data, err := os.ReadFile(filepath.Join("fixtures", "push", test.name+".json"))
			require.NoError(t, err)

			event := ring.ParseFCMNotification(data)
			require.Equal(t, test.deviceID, event.DeviceID)
			require.Equal(t, test.action, event.Action)
			require.Equal(t, test.eventID, event.EventID)
			require.True(t, test.occurredAt.Equal(event.OccurredAt), event.OccurredAt)
		})
	}
}

func TestFCMUnexpectedEventDetailKeepsTheRest(t *testing.T) {
	t.Parallel()

	event := ring.ParseFCMNotification([]byte(
		`{"android_config":{"category":"motion"},"data":{"device":{"id":7},` +
			`"event":{"ding":{"id":5},"eventito":{"timestamp":"now"}}}}`,
	))
	require.Equal(t, "7", event.DeviceID)
	require.Equal(t, ring.PushActionMotion, event.Action)
	require.Empty(t, event.EventID)
	require.True(t, event.OccurredAt.IsZero())
}
