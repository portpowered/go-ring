package ringapimodels

// DeviceFamily represents the family/type of a Ring device.
type DeviceFamily string

const (
	DeviceFamilyDoorbell   DeviceFamily = "doorbots"
	DeviceFamilyChime      DeviceFamily = "chimes"
	DeviceFamilyStickUpCam DeviceFamily = "stickup_cams"
	DeviceFamilyOther      DeviceFamily = "other"
)

// Device capabilities are reported when the device's model has them or an inventory field confirms them.
const (
	DeviceCapabilityLight             DeviceCapability = "light"
	DeviceCapabilityMotionDetection   DeviceCapability = "motion_detection"
	DeviceCapabilitySiren             DeviceCapability = "siren"
	DeviceCapabilityLiveView          DeviceCapability = "live_view"
	DeviceCapabilityPtzPanStep        DeviceCapability = "ptz_pan_step"
	DeviceCapabilityPtzTiltStep       DeviceCapability = "ptz_tilt_step"
	DeviceCapabilityPtzPanContinuous  DeviceCapability = "ptz_pan_continuous"
	DeviceCapabilityPtzTiltContinuous DeviceCapability = "ptz_tilt_continuous"
	// DeviceCapabilityHistory means Ring keeps a list of the device's events.
	DeviceCapabilityHistory DeviceCapability = "history"
	// DeviceCapabilityVolume means the device has a volume setting.
	DeviceCapabilityVolume DeviceCapability = "volume"
	// DeviceCapabilityBattery means the device can run on a battery.
	DeviceCapabilityBattery DeviceCapability = "battery"
	// DeviceCapabilityOpen means the device can unlock a door.
	DeviceCapabilityOpen DeviceCapability = "open"
	// DeviceCapabilityKnock means the device notices a knock on the door.
	DeviceCapabilityKnock DeviceCapability = "knock"
	// DeviceCapabilityPreRoll means recordings start a few seconds before the event.
	DeviceCapabilityPreRoll DeviceCapability = "pre_roll"
	// DeviceCapabilityDing means someone can ring the device.
	DeviceCapabilityDing DeviceCapability = "ding"
)

const (
	EventKindMotion   EventKind = "motion"
	EventKindDing     EventKind = "ding"
	EventKindOnDemand EventKind = "on_demand"
)
