package runtime

import (
	"context"
	"time"
)

// ImageFactory is private to a single trusted Native deployment. Inputs are
// content-addressed, with no caller-controlled host filesystem paths.
type ImageFactory interface {
	Build(context.Context, ImageRequest) (ImageReceipt, error)
	LookupImage(ctx context.Context, tenantID, jobID string) (ImageReceipt, error)
	RevalidateImage(ctx context.Context, tenantID, jobID string) (ImageReceipt, error)
	ReleaseImage(ctx context.Context, tenantID, jobID, expectedBuild string) error
}

type ImageRequest struct {
	TenantID, JobID, RuntimeInstanceID, TemplateRevisionID string
	SourceSHA256                                           string
	SourceSize                                             int64
	BaseBuildRef                                           string
	Packages                                               []ImagePackage
	Script                                                 string
	KernelSHA256                                           string `json:",omitempty"`
	KernelSize                                             int64  `json:",omitempty"`
	KernelBuildRef                                         string `json:",omitempty"`
	KernelRevisionID                                       string `json:",omitempty"`
	AutoCleanup                                            bool   `json:",omitempty"`
}
type ImagePackage struct {
	Name, SHA256 string
	Size         int64
}
type ImageTool struct {
	Name, Version, Executable string
	Default                   bool
}
type ImageDesktop struct {
	Available      bool     `json:"available"`
	Environments   []string `json:"environments"`
	DisplayServers []string `json:"display_servers"`
}
type ImageBrowser struct {
	Name           string `json:"name"`
	Source         string `json:"source"`
	Version        string `json:"version,omitempty"`
	BundleRevision string `json:"bundle_revision,omitempty"`
	Executable     string `json:"executable_path"`
}
type ImageBrowsers struct {
	Supported bool           `json:"supported"`
	Items     []ImageBrowser `json:"items"`
}
type ImageReceipt struct {
	BuildRef, MarkerSHA256, RootFSSHA256, KernelSHA256, GuestAgentSHA256 string
	SizeBytes                                                            int64
	MeasuredTools                                                        []ImageTool
	Distribution, DistributionVersion, Libc, GuestKernel, ProbeSHA256    string
	ColdBoots                                                            int
	VerifiedAt                                                           time.Time
	NodePNPM                                                             bool
	KernelSizeBytes                                                      int64          `json:",omitempty"`
	Desktop                                                              *ImageDesktop  `json:",omitempty"`
	Browsers                                                             *ImageBrowsers `json:",omitempty"`
}
