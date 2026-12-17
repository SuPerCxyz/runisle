package nativeguest

// ImageAction is used only by the dedicated, offline preparation microVM.
// The JSON line is followed by raw packages in the declared order.
type ImageAction struct {
	Marker      string
	Script      string
	Packages    []ImageInput
	AutoCleanup bool `json:",omitempty"`
}
type ImageInput struct {
	Name, SHA256 string
	Size         int64
}
