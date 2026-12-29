package ring

import (
	"slices"

	"github.com/portpowered/go-ring/internal/generatedhttp"
	"github.com/portpowered/go-ring/pkg/ringapimodels"
)

// modelCapabilities returns the features that every device of this model has. The model lists follow
// python-ring-doorbell. A model that is not listed gets only the features its whole class has.
func modelCapabilities(raw generatedhttp.Device, class ringapimodels.DeviceType) []ringapimodels.DeviceCapability {
	switch class {
	case ringapimodels.DeviceTypeCamera:
		return cameraCapabilities(raw)
	case ringapimodels.DeviceTypeDoorbell:
		return doorbellCapabilities(generatedhttp.DoorbellDeviceKind(raw.Kind))
	case ringapimodels.DeviceTypeChime:
		return []ringapimodels.DeviceCapability{ringapimodels.DeviceCapabilityVolume}
	case ringapimodels.DeviceTypeOther:
		return intercomCapabilities(generatedhttp.OtherDeviceKind(raw.Kind))
	default:
		return nil
	}
}

func cameraCapabilities(raw generatedhttp.Device) []ringapimodels.DeviceCapability {
	capabilities := []ringapimodels.DeviceCapability{ringapimodels.DeviceCapabilityHistory}
	kind := generatedhttp.CameraDeviceKind(raw.Kind)

	if !kind.Valid() {
		return capabilities
	}

	capabilities = append(capabilities,
		ringapimodels.DeviceCapabilityLiveView, ringapimodels.DeviceCapabilityMotionDetection)

	if slices.Contains([]generatedhttp.CameraDeviceKind{
		generatedhttp.HpCamV1, generatedhttp.FloodlightV2, generatedhttp.FloodlightPro,
		generatedhttp.CocoaFloodlight, generatedhttp.CocoaFloodlightV2, generatedhttp.OspreyFloodlight,
		generatedhttp.HpCamV2, generatedhttp.SpotlightwV2, generatedhttp.CocoaSpotlight,
		generatedhttp.CocoaSpotlightV2, generatedhttp.StickupCamV4, generatedhttp.StickupCamLongfin,
	}, kind) {
		capabilities = append(capabilities, ringapimodels.DeviceCapabilityLight)
	}

	// Only the first two stick up cameras have no siren.
	if kind != generatedhttp.StickupCam && kind != generatedhttp.StickupCamV3 {
		capabilities = append(capabilities, ringapimodels.DeviceCapabilitySiren)
	}

	if cameraHasBattery(raw, kind) {
		capabilities = append(capabilities, ringapimodels.DeviceCapabilityBattery)
	}

	return capabilities
}

// cameraHasBattery reports whether a camera runs on a battery. The Outdoor Cam Plus and 2K are sold
// with and without one, so for those the inventory decides. Other wired cameras also report a battery
// life of 100, so that field says nothing about them.
func cameraHasBattery(raw generatedhttp.Device, kind generatedhttp.CameraDeviceKind) bool {
	if kind == generatedhttp.CocoaCameraV2 || kind == generatedhttp.ChromisStickup {
		if raw.Health != nil && raw.Health.BatteryPresent != nil {
			return *raw.Health.BatteryPresent
		}

		return raw.BatteryLife != nil || raw.BatteryLife2 != nil
	}

	return slices.Contains([]generatedhttp.CameraDeviceKind{
		generatedhttp.StickupCam, generatedhttp.StickupCamV3, generatedhttp.StickupCamLunar,
		generatedhttp.StickupCamV4, generatedhttp.CocoaCamera,
	}, kind)
}

func doorbellCapabilities(kind generatedhttp.DoorbellDeviceKind) []ringapimodels.DeviceCapability {
	capabilities := []ringapimodels.DeviceCapability{
		ringapimodels.DeviceCapabilityHistory, ringapimodels.DeviceCapabilityVolume,
	}

	if !kind.Valid() {
		return capabilities
	}

	capabilities = append(capabilities, ringapimodels.DeviceCapabilityLiveView,
		ringapimodels.DeviceCapabilityMotionDetection, ringapimodels.DeviceCapabilityDing)

	if !slices.Contains([]generatedhttp.DoorbellDeviceKind{
		generatedhttp.LpdV1, generatedhttp.LpdV2, generatedhttp.LpdV3, generatedhttp.LpdV4,
		generatedhttp.JboxV1, generatedhttp.DoorbellGrahamCracker, generatedhttp.DoorbellTahoe,
		generatedhttp.CocoaDoorbellV4w, generatedhttp.CocoaDoorbellV5,
	}, kind) {
		capabilities = append(capabilities, ringapimodels.DeviceCapabilityBattery)
	}

	if kind == generatedhttp.DoorbellPortal {
		capabilities = append(capabilities, ringapimodels.DeviceCapabilityKnock)
	}

	if slices.Contains([]generatedhttp.DoorbellDeviceKind{
		generatedhttp.DoorbellScallop, generatedhttp.CocoaDoorbellV3, generatedhttp.CocoaDoorbellV4,
		generatedhttp.CocoaDoorbellV4w, generatedhttp.CocoaDoorbellV5,
	}, kind) {
		capabilities = append(capabilities, ringapimodels.DeviceCapabilityPreRoll)
	}

	return capabilities
}

func intercomCapabilities(kind generatedhttp.OtherDeviceKind) []ringapimodels.DeviceCapability {
	if kind != generatedhttp.IntercomHandsetAudio && kind != generatedhttp.IntercomHandsetVideo {
		return nil
	}

	capabilities := []ringapimodels.DeviceCapability{
		ringapimodels.DeviceCapabilityHistory, ringapimodels.DeviceCapabilityOpen, ringapimodels.DeviceCapabilityDing,
	}
	if kind == generatedhttp.IntercomHandsetVideo {
		capabilities = append(capabilities, ringapimodels.DeviceCapabilityLiveView)
	}

	return capabilities
}
