package replay_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/portpowered/go-ring/internal/protocol"
	"github.com/portpowered/go-ring/internal/testkit/replay"
	"github.com/portpowered/go-ring/pkg/generatedhttp"
	"github.com/portpowered/go-ring/pkg/ring"
	"github.com/portpowered/go-ring/pkg/ringapimodels"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

type referenceCatalog struct {
	Models []referenceModel `json:"models"`
}

type referenceModel struct {
	Kind         string   `json:"kind"`
	Family       string   `json:"family"`
	Capabilities []string `json:"capabilities"`
}

type kindSchema struct {
	Enum []string `yaml:"enum"`
}

type kindComponents struct {
	Schemas map[string]yaml.Node `yaml:"schemas"`
}

type kindDocument struct {
	Components kindComponents `yaml:"components"`
}

// The v3 inventory gives no family, so each entry here holds only the hardware kind. The client has
// to report the same class and capabilities as python-ring-doorbell for every model.
func TestDeviceModelsMatchPythonRingDoorbell(t *testing.T) {
	t.Parallel()

	models := referenceModels(t)
	inventory := make([]generatedhttp.Device, len(models))
	kinds := make([]string, len(models))

	for i, model := range models {
		inventory[i] = capabilityDeviceFixture(int64(i+1), model.Kind, model.Kind, nil, nil, nil)
		kinds[i] = model.Kind
	}

	require.ElementsMatch(t, catalogKinds(t), kinds, "the schema and the reference list the same models")

	classes := map[string]ringapimodels.DeviceType{
		string(generatedhttp.StickupCams): ringapimodels.DeviceTypeCamera,
		string(generatedhttp.Doorbots):    ringapimodels.DeviceTypeDoorbell,
		string(generatedhttp.Chimes):      ringapimodels.DeviceTypeChime,
		string(generatedhttp.Other):       ringapimodels.DeviceTypeOther,
	}

	for i, device := range listInventory(t, inventory) {
		require.Equal(t, classes[models[i].Family], device.Type, device.Kind)
		require.ElementsMatch(t, models[i].Capabilities, referenceNames(device.Capabilities), device.Kind)
	}
}

// The Outdoor Cam Plus and 2K are sold with and without a battery. Other models have one or not, and
// Ring's battery_present outranks a level that a camera without a battery can still report.
func TestBatteryComesFromTheInventoryWhenTheModelDoesNotSettleIt(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, fields            string
		outdoor, wired, unknown bool
	}{
		{name: "nothing", fields: `{}`, outdoor: false, wired: false, unknown: false},
		{name: "present", fields: `{"health":{"battery_present":true}}`, outdoor: true, wired: true, unknown: true},
		{name: "absent with a life", fields: `{"battery_life":50,"health":{"battery_present":false}}`,
			outdoor: false, wired: false, unknown: false},
		{name: "absent with a level", fields: `{"health":{"battery_present":false,"battery_level":80}}`,
			outdoor: false, wired: false, unknown: false},
		{name: "first battery life", fields: `{"battery_life":50}`, outdoor: true, wired: false, unknown: false},
		{name: "second battery life", fields: `{"battery_life_2":50}`, outdoor: true, wired: false, unknown: false},
		{name: "null life", fields: `{"battery_life":null,"battery_life_2":null}`,
			outdoor: false, wired: false, unknown: false},
		{name: "null presence with a life", fields: `{"battery_life":50,"health":{"battery_present":null}}`,
			outdoor: true, wired: false, unknown: false},
		{name: "level", fields: `{"health":{"battery_level":40}}`, outdoor: true, wired: true, unknown: true},
		{name: "percentage", fields: `{"health":{"battery_percentage":80}}`, outdoor: true, wired: true, unknown: true},
		{name: "level out of range", fields: `{"health":{"battery_level":4081}}`,
			outdoor: false, wired: false, unknown: false},
		{name: "percentage out of range", fields: `{"health":{"battery_percentage":101}}`,
			outdoor: false, wired: false, unknown: false},
	} {
		for kind, want := range map[string]bool{
			"cocoa_camera_v2": tc.outdoor, "chromis_stickup": tc.outdoor,
			"stickup_cam_wired": tc.wired, "future_ring_camera": tc.unknown,
		} {
			device := capabilityDeviceFixture(1, kind, kind, nil, nil, nil)
			require.NoError(t, json.Unmarshal([]byte(tc.fields), &device))
			device.Id, device.Kind, device.Description = 1, kind, kind

			got := listInventory(t, []generatedhttp.Device{device})[0].Supports(ringapimodels.DeviceCapabilityBattery)
			require.Equal(t, want, got, "%s: %s", kind, tc.name)
		}
	}
}

// These are the capabilities that python-ring-doorbell does not report.
func TestDeviceCapabilitiesBeyondPythonRingDoorbell(t *testing.T) {
	t.Parallel()

	off := false
	commands := []string{
		protocol.RPCPanStep, protocol.RPCTiltStep, protocol.RPCPanContinuous, protocol.RPCTiltContinuous,
	}
	unlisted := func(kind string) generatedhttp.Device {
		return capabilityDeviceFixture(1, kind, kind, nil, nil, nil)
	}

	turning := unlisted("stickup_cam_mini_ptz_v1")
	turning.Health = capabilityHealthFixture(nil, nil, &commands)

	siren := unlisted("stickup_cam")
	siren.Health = capabilityHealthFixture(&off, nil, nil)

	motion := unlisted("future_ring_camera")
	require.NoError(t, json.Unmarshal([]byte(`{"settings":{"motion_detection_enabled":false}}`), &motion))

	for _, tc := range []struct {
		name   string
		device generatedhttp.Device
		want   []ringapimodels.DeviceCapability
	}{
		{name: "pan and tilt", device: turning, want: []ringapimodels.DeviceCapability{
			ringapimodels.DeviceCapabilityPtzPanStep, ringapimodels.DeviceCapabilityPtzTiltStep,
			ringapimodels.DeviceCapabilityPtzPanContinuous, ringapimodels.DeviceCapabilityPtzTiltContinuous,
		}},
		{name: "siren", device: siren, want: []ringapimodels.DeviceCapability{ringapimodels.DeviceCapabilitySiren}},
		{name: "motion in the settings", device: motion,
			want: []ringapimodels.DeviceCapability{ringapimodels.DeviceCapabilityMotionDetection}},
	} {
		devices := listInventory(t, []generatedhttp.Device{unlisted(tc.device.Kind), tc.device})
		require.ElementsMatch(t, append(tc.want, devices[0].Capabilities...), devices[1].Capabilities, tc.name)
	}
}

func referenceModels(t *testing.T) []referenceModel {
	t.Helper()

	body, err := os.ReadFile(filepath.Join("fixtures", "models", "reference", "python-ring-doorbell.json"))
	require.NoError(t, err)

	var catalog referenceCatalog

	require.NoError(t, json.Unmarshal(body, &catalog))
	require.NotEmpty(t, catalog.Models)

	return catalog.Models
}

func catalogKinds(t *testing.T) []string {
	t.Helper()

	body, err := os.ReadFile(filepath.Join("..", "..", "api", "openapi.yaml"))
	require.NoError(t, err)

	var document kindDocument

	require.NoError(t, yaml.Unmarshal(body, &document))

	var kinds []string

	for _, name := range []string{"CameraDeviceKind", "DoorbellDeviceKind", "ChimeDeviceKind", "OtherDeviceKind"} {
		node := document.Components.Schemas[name]

		var schema kindSchema

		require.NoError(t, node.Decode(&schema))
		require.NotEmpty(t, schema.Enum, name)
		kinds = append(kinds, schema.Enum...)
	}

	return kinds
}

// referenceNames gives the capabilities the names that python-ring-doorbell uses.
func referenceNames(capabilities []ringapimodels.DeviceCapability) []string {
	names := make([]string, len(capabilities))
	for i, capability := range capabilities {
		names[i] = capability
		if capability == ringapimodels.DeviceCapabilityLiveView {
			names[i] = "video"
		}
	}

	return names
}

func listInventory(t *testing.T, inventory []generatedhttp.Device) []ringapimodels.Device {
	t.Helper()

	exchange := deviceListExchange(t, "https://api.ring.com")

	var list generatedhttp.DeviceList

	list.Devices = inventory
	body, err := json.Marshal(list)
	require.NoError(t, err)

	exchange.Response.Body = body
	transport := replay.NewTransport(exchange)
	client, err := ring.NewClient(ring.WithHTTPClient(&http.Client{Transport: transport}))
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })

	response, err := client.ListDevices(context.Background(),
		ring.ListDevicesRequest{Auth: ring.AuthContext{AccessToken: "replay-token", HardwareID: ""}})
	require.NoError(t, err)
	require.Len(t, response.Devices, len(inventory))
	require.NoError(t, transport.AssertConsumed())

	return response.Devices
}
