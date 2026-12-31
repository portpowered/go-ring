package ring

import (
	"context"
	"encoding/json"
	"math"
	"slices"
	"strconv"

	"github.com/portpowered/go-ring/internal/generatedhttp"
	"github.com/portpowered/go-ring/internal/protocol"
	"github.com/portpowered/go-ring/pkg/ringapimodels"
	"github.com/portpowered/go-ring/pkg/ringtypes"
)

// unreadBatteryLevelPath names a battery level that is neither a number nor numeric text. The wire
// model keeps such a level undecoded, so the inventory decoder does not report it.
const unreadBatteryLevelPath = "devices[].health.battery_level"

// ListDevices retrieves all devices associated with the account.
func (c *Client) ListDevices(ctx context.Context, req ListDevicesRequest) (*ringapimodels.DevicesResponse, error) {
	ctx = c.accountContext(ctx, req.Auth)

	inventory, err := c.restClient.GetDevices(ctx)
	if err != nil {
		return nil, err
	}

	response := &ringapimodels.DevicesResponse{
		Devices:      make([]ringapimodels.Device, 0, len(inventory.List.Devices)),
		UnreadFields: inventory.UnreadFields,
	}
	for _, raw := range inventory.List.Devices {
		response.Devices = append(response.Devices, convertDevice(raw))

		if hasUnreadBatteryLevel(raw.Health) {
			response.UnreadFields = append(response.UnreadFields, unreadBatteryLevelPath)
		}
	}

	slices.Sort(response.UnreadFields)
	response.UnreadFields = slices.Compact(response.UnreadFields)

	return response, nil
}

// GetDevice retrieves a specific device by ID.
func (c *Client) GetDevice(ctx context.Context, req GetDeviceRequest) (*ringapimodels.Device, error) {
	ctx = c.accountContext(ctx, req.Auth)

	devices, err := c.ListDevices(ctx, ListDevicesRequest{Auth: req.Auth})
	if err != nil {
		return nil, err
	}

	for i := range devices.Devices {
		if devices.Devices[i].ID == req.DeviceID {
			return &devices.Devices[i], nil
		}
	}

	return nil, ringapimodels.NewNotFoundError("device not found", nil)
}

// UpdateDeviceHealth refreshes health data via the generic device route.
func (c *Client) UpdateDeviceHealth(
	ctx context.Context,
	req UpdateDeviceHealthRequest,
) (*ringapimodels.DeviceHealth, error) {
	ctx = c.accountContext(ctx, req.Auth)

	deviceIDInt, err := settingsDeviceID(req.DeviceID)
	if err != nil {
		return nil, err
	}

	health, err := c.restClient.GetDeviceHealth(ctx, deviceIDInt)
	if err != nil {
		return nil, err
	}

	return convertToDeviceHealth(health), nil
}

// getDeviceName returns the device name, using Description if Name is empty.
func getDeviceName(raw generatedhttp.Device) string {
	if raw.Name != nil && *raw.Name != "" {
		return *raw.Name
	}

	return raw.Description
}

// getDeviceTimezone returns the device timezone, using TimeZone if Timezone is empty.
func getDeviceTimezone(raw generatedhttp.Device) string {
	if raw.Timezone != nil && *raw.Timezone != "" {
		return *raw.Timezone
	}

	return wireString(raw.TimeZone)
}

// motionDetectionEnabled returns the motion detection switch. The v3 inventory reports it inside
// the device's settings, and older responses report it on the device itself.
func motionDetectionEnabled(raw generatedhttp.Device) *bool {
	if raw.MotionDetectionEnabled != nil || raw.Settings == nil {
		return raw.MotionDetectionEnabled
	}

	return raw.Settings.MotionDetectionEnabled
}

func wireString(value *string) string {
	if value != nil {
		return *value
	}

	return ""
}

func convertDevice(raw generatedhttp.Device) ringapimodels.Device {
	class := deviceType(raw)

	device := ringapimodels.Device{
		ID:                     strconv.FormatInt(raw.Id, 10),
		Name:                   getDeviceName(raw),
		Kind:                   raw.Kind,
		Type:                   class,
		Family:                 wireString(raw.Family),
		Address:                wireString(raw.Address),
		Timezone:               getDeviceTimezone(raw),
		WifiName:               raw.WifiName,
		WifiSignalStrength:     raw.WifiSignalStrength,
		Volume:                 raw.Volume,
		LightBrightness:        raw.LightBrightness,
		MotionDetectionEnabled: motionDetectionEnabled(raw),
		Capabilities:           deviceCapabilities(raw, class),
		Health:                 nil,
	}

	if raw.Health != nil {
		device.Health = convertInventoryHealth(raw.Health)
	}

	return device
}

// deviceType uses the schema's known hardware catalogs. Capabilities describe
// supported operations independently and cannot establish a hardware class.
func deviceType(raw generatedhttp.Device) ringapimodels.DeviceType {
	switch wireString(raw.Family) {
	case string(generatedhttp.Doorbots), string(generatedhttp.AuthorizedDoorbots):
		return ringapimodels.DeviceTypeDoorbell
	case string(generatedhttp.Chimes):
		return ringapimodels.DeviceTypeChime
	case string(generatedhttp.StickupCams):
		return ringapimodels.DeviceTypeCamera
	case "", string(generatedhttp.Other):
		// Missing and generic families may still have a known hardware kind.
	default:
		return ringapimodels.DeviceTypeOther
	}

	switch {
	case generatedhttp.CameraDeviceKind(raw.Kind).Valid():
		return ringapimodels.DeviceTypeCamera
	case generatedhttp.DoorbellDeviceKind(raw.Kind).Valid():
		return ringapimodels.DeviceTypeDoorbell
	case generatedhttp.ChimeDeviceKind(raw.Kind).Valid():
		return ringapimodels.DeviceTypeChime
	default:
		return ringapimodels.DeviceTypeOther
	}
}

// deviceCapabilities adds what this device's inventory entry reports to what its model has. The
// inventory is the only source for pan and tilt, and for models that are not in the catalog.
func deviceCapabilities(raw generatedhttp.Device, class ringapimodels.DeviceType) []ringapimodels.DeviceCapability {
	capabilities := make([]ringapimodels.DeviceCapability, 0)

	for _, capability := range slices.Concat(modelCapabilities(raw, class), reportedCapabilities(raw)) {
		if !slices.Contains(capabilities, capability) {
			capabilities = append(capabilities, capability)
		}
	}

	return capabilities
}

func reportedCapabilities(raw generatedhttp.Device) []ringapimodels.DeviceCapability {
	var capabilities []ringapimodels.DeviceCapability
	if raw.HasLight != nil && *raw.HasLight {
		capabilities = append(capabilities, ringapimodels.DeviceCapabilityLight)
	}

	if motionDetectionEnabled(raw) != nil {
		capabilities = append(capabilities, ringapimodels.DeviceCapabilityMotionDetection)
	}

	if raw.Health == nil {
		return capabilities
	}

	if raw.Health.SirenOn != nil {
		capabilities = append(capabilities, ringapimodels.DeviceCapabilitySiren)
	}

	if reportedBattery(raw.Health) {
		capabilities = append(capabilities, ringapimodels.DeviceCapabilityBattery)
	}

	if raw.Health.VodEnabled != nil && *raw.Health.VodEnabled {
		capabilities = append(capabilities, ringapimodels.DeviceCapabilityLiveView)
	}

	if raw.Health.SupportedRpcCommands == nil {
		return capabilities
	}

	for _, command := range *raw.Health.SupportedRpcCommands {
		switch command {
		case protocol.RPCPanStep:
			capabilities = append(capabilities, ringapimodels.DeviceCapabilityPtzPanStep)
		case protocol.RPCTiltStep:
			capabilities = append(capabilities, ringapimodels.DeviceCapabilityPtzTiltStep)
		case protocol.RPCPanContinuous:
			capabilities = append(capabilities, ringapimodels.DeviceCapabilityPtzPanContinuous)
		case protocol.RPCTiltContinuous:
			capabilities = append(capabilities, ringapimodels.DeviceCapabilityPtzTiltContinuous)
		}
	}

	return capabilities
}

// reportedBattery reports whether the inventory shows a battery. Ring's own answer comes first,
// because a camera without one can still report a level.
func reportedBattery(health *generatedhttp.DeviceHealth) bool {
	switch {
	case health.BatteryPresent != nil:
		return *health.BatteryPresent
	case health.BatteryPercentage != nil:
		return *health.BatteryPercentage >= 0 && *health.BatteryPercentage <= 100
	default:
		level := wireBatteryLevel(health.BatteryLevel)

		return level != nil && *level >= 0 && *level <= 100
	}
}

// wireBatteryLevel returns the level in whole percent, or nil when it is absent or not a number.
func wireBatteryLevel(wire *generatedhttp.DeviceHealth_BatteryLevel) *int {
	if wire == nil {
		return nil
	}

	encoded, err := wire.MarshalJSON()
	if err != nil {
		return nil
	}

	var reading *ringtypes.BatteryReading

	err = json.Unmarshal(encoded, &reading)
	if err != nil || reading == nil {
		return nil
	}

	percent := math.Round(float64(*reading))
	if math.Abs(percent) > math.MaxInt32 {
		return nil
	}

	level := int(percent)

	return &level
}

// hasUnreadBatteryLevel reports whether Ring sent a level that wireBatteryLevel leaves out.
func hasUnreadBatteryLevel(health *generatedhttp.DeviceHealth) bool {
	if health == nil || health.BatteryLevel == nil || wireBatteryLevel(health.BatteryLevel) != nil {
		return false
	}

	encoded, err := health.BatteryLevel.MarshalJSON()

	return err != nil || string(encoded) != "null"
}

// convertInventoryHealth maps typed inventory health into the public projection.
func convertInventoryHealth(raw *generatedhttp.DeviceHealth) *ringapimodels.DeviceHealth {
	return &ringapimodels.DeviceHealth{
		BatteryLevel:    wireBatteryLevel(raw.BatteryLevel),
		BatteryStatus:   raw.BatteryStatus,
		SignalStrength:  raw.SignalStrength,
		FirmwareVersion: raw.FirmwareVersion,
		LastUpdate:      raw.LastUpdate,
	}
}

// convertToDeviceHealth converts the separate legacy health endpoint's JSON.
func convertToDeviceHealth(raw *generatedhttp.LegacyDeviceHealth) *ringapimodels.DeviceHealth {
	return &ringapimodels.DeviceHealth{
		BatteryLevel:    raw.BatteryLevel,
		BatteryStatus:   raw.BatteryStatus,
		SignalStrength:  raw.SignalStrength,
		FirmwareVersion: raw.FirmwareVersion,
		LastUpdate:      raw.LastUpdate,
	}
}
