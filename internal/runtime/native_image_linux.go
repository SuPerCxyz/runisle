package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

type NativeImageConfig struct {
	Store                   string
	TenantID                string
	RuntimeInstanceID       string
	UploadUID               int
	Helper                  NativeAsset
	GuestAgentSHA256        string
	OutputAgentSHA256       string   `json:"-"`
	LegacyGuestAgentSHA256  []string `json:"-"`
	LegacyOutputAgentSHA256 []string `json:"-"`
}
type nativeImage struct {
	build, marker string
	root, kernel  NativeAsset
	kernelBytes   int64
	helper        bool
}
type nativeFactory struct {
	serial sync.Mutex
	mu     sync.RWMutex
	loaded map[string]nativeImage
}
type sealedImage struct {
	TenantID, JobID, RequestDigest, Host string
	Receipt                              ImageReceipt
}

var imageID = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9._:-]{0,127}$")
var jobID = regexp.MustCompile("^vmimg_[a-z0-9]{1,100}$")
var imagePackageName = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_.+-]{0,119}$")

func (c *NativeClient) imageRPC(ctx context.Context, op string, in ImageRequest) (ImageReceipt, error) {
	out, err := c.call(ctx, nativeRequest{Action: op, Image: &in})
	if err != nil {
		return ImageReceipt{}, err
	}
	if out.Image == nil {
		return ImageReceipt{}, nativeUnknown()
	}
	return *out.Image, nil
}
func (c *NativeClient) Build(ctx context.Context, in ImageRequest) (ImageReceipt, error) {
	return c.imageRPC(ctx, "image_build", in)
}
func (c *NativeClient) LookupImage(ctx context.Context, t, j string) (ImageReceipt, error) {
	return c.imageRPC(ctx, "image_lookup", ImageRequest{TenantID: t, JobID: j})
}
func (c *NativeClient) RevalidateImage(ctx context.Context, t, j string) (ImageReceipt, error) {
	return c.imageRPC(ctx, "image_revalidate", ImageRequest{TenantID: t, JobID: j})
}
func (c *NativeClient) ReleaseImage(ctx context.Context, t, j, expectedBuild string) error {
	_, err := c.imageRPC(ctx, "image_release", ImageRequest{TenantID: t, JobID: j, BaseBuildRef: expectedBuild})
	return err
}

var _ ImageFactory = (*NativeClient)(nil)

func imageDigest(v any) string {
	b, _ := json.Marshal(v)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
func (n *Native) imagesDir() string { return filepath.Join(n.cfg.Root, "images") }
func (n *Native) revision(build string) (nativeImage, bool) {
	if build == n.build {
		return nativeImage{build: n.build, marker: n.cfg.MarkerSHA256, root: n.cfg.RootFS, kernel: n.cfg.Kernel}, true
	}
	n.factory.mu.RLock()
	defer n.factory.mu.RUnlock()
	image, ok := n.factory.loaded[build]
	return image, ok
}
func (n *Native) imageMarker(ref Ref) string {
	vm, err := n.lookup(ref)
	if err != nil {
		return ""
	}
	return vm.image.marker
}
func (n *Native) rememberImage(path string, rec ImageReceipt) {
	n.factory.mu.Lock()
	defer n.factory.mu.Unlock()
	n.factory.loaded[rec.BuildRef] = n.sealedRevision(path, rec)
}
func (n *Native) loadImages() error {
	c := n.cfg.ImageFactory
	if c == nil {
		return nil
	}
	if !imageID.MatchString(c.TenantID) || !imageID.MatchString(c.RuntimeInstanceID) || !filepath.IsAbs(c.Store) || filepath.Clean(c.Store) != c.Store || c.UploadUID < 1 || !c.validAgents() || !n.cfg.GracefulStop {
		return errors.New("invalid Native image factory configuration")
	}
	if err := copyNativeAsset(context.Background(), c.Helper, io.Discard); err != nil {
		return err
	}
	dir := n.imagesDir()
	if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	if err := syncNativeDirectory(n.cfg.Root); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	n.factory.loaded = make(map[string]nativeImage)
	for _, ent := range entries {
		if !ent.IsDir() {
			return errors.New("invalid Native image entry")
		}
		name := ent.Name()
		if strings.HasPrefix(name, ".building-") || strings.HasPrefix(name, ".released-") {
			if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
				return err
			}
			continue
		}
		if !jobID.MatchString(name) {
			return errors.New("unexpected Native image directory")
		}
		img, err := n.readImage(name)
		if err != nil {
			return err
		}
		n.rememberImage(filepath.Join(dir, name), img.Receipt)
	}
	return nil
}
func (n *Native) readImage(job string) (sealedImage, error) {
	var img sealedImage
	path := filepath.Join(n.imagesDir(), job)
	data, err := os.ReadFile(filepath.Join(path, "receipt.json"))
	if err != nil {
		return img, err
	}
	if json.Unmarshal(data, &img) != nil || img.Host != n.fingerprint || img.TenantID != n.cfg.ImageFactory.TenantID || img.JobID != job || !nativeDigest.MatchString(img.RequestDigest) {
		return img, errors.New("invalid image receipt")
	}
	r := img.Receipt
	probe := r.ProbeSHA256
	r.ProbeSHA256 = ""
	if probe != imageDigest(r) {
		return img, errors.New("invalid image probe digest")
	}
	r.ProbeSHA256 = probe
	info, e := os.Lstat(filepath.Join(path, "root.ext4"))
	if e != nil || !info.Mode().IsRegular() || info.Size() != r.SizeBytes || r.BuildRef != n.imageBuildRef(r) || r.ColdBoots != 2 || !n.validSealedKernel(path, r) || !n.cfg.ImageFactory.trustsImageAgent(r.GuestAgentSHA256) || !nativeDigest.MatchString(r.RootFSSHA256) || !nativeDigest.MatchString(r.MarkerSHA256) {
		return img, errors.New("image receipt and immutable artifact differ")
	}
	return img, nil
}
func (n *Native) imageBuildRef(r ImageReceipt) string {
	// Keep every existing platform-kernel identity byte-for-byte compatible.
	if r.KernelSizeBytes != 0 {
		return "sha256:" + imageDigest([]string{"runisle/image/2", n.build, r.KernelSHA256, r.RootFSSHA256, r.MarkerSHA256, r.GuestAgentSHA256})
	}
	return "sha256:" + imageDigest([]string{"runisle/image/1", n.build, r.RootFSSHA256, r.MarkerSHA256, r.GuestAgentSHA256})
}
func saveSealedImage(dir string, img sealedImage) error {
	b, err := json.Marshal(img)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".receipt-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, e := f.Write(b)
	if err = errors.Join(e, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err = os.Rename(f.Name(), filepath.Join(dir, "receipt.json")); err != nil {
		return err
	}
	return syncNativeDirectory(dir)
}

func (n *Native) imageRequest(ctx context.Context, action string, in *ImageRequest) (*ImageReceipt, error) {
	c := n.cfg.ImageFactory
	if c == nil || in == nil || in.TenantID != c.TenantID || !jobID.MatchString(in.JobID) {
		return nil, nativeProblem("IMAGE_FACTORY_UNAVAILABLE", "No matching Native image factory is configured.", 422)
	}
	n.factory.serial.Lock()
	defer n.factory.serial.Unlock()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	dir := filepath.Join(n.imagesDir(), in.JobID)
	prior, err := n.readImage(in.JobID)
	if errors.Is(err, os.ErrNotExist) {
		if _, statErr := os.Lstat(dir); !errors.Is(statErr, os.ErrNotExist) {
			return nil, nativeProblem("IMAGE_INTEGRITY", "The image receipt is missing.", 409)
		}
		switch action {
		case "image_release":
			// A previous attempt may have detached the directory but failed to
			// remove it (or lost the acknowledgement). Confirm reclamation first.
			gone := filepath.Join(n.imagesDir(), ".released-"+in.JobID)
			if _, e := os.Lstat(gone); errors.Is(e, os.ErrNotExist) {
				if _, e = os.Stat(n.imagesDir()); errors.Is(e, os.ErrNotExist) {
					return &ImageReceipt{}, nil
				}
				return &ImageReceipt{}, syncNativeDirectory(n.imagesDir())
			} else if e != nil {
				return nil, e
			}
			return n.eraseReleasedImage(gone)
		case "image_build":
			return n.buildImage(ctx, *in, dir)
		default:
			return nil, nativeProblem("IMAGE_NOT_FOUND", "No sealed image exists.", 404)
		}
	}
	if err != nil {
		return nil, nativeProblem("IMAGE_INTEGRITY", "The saved image failed integrity checks.", 409)
	}
	r := prior.Receipt
	switch action {
	case "image_build":
		if imageDigest(in) != prior.RequestDigest {
			return nil, nativeProblem("IMAGE_CONFLICT", "This image job already names a different request.", 409)
		}
	case "image_revalidate":
		r, err = n.verifyImage(ctx, dir, r)
		if err != nil {
			return nil, err
		}
		prior.Receipt = r
		if err = saveSealedImage(dir, prior); err != nil {
			return nil, err
		}
	case "image_release":
		if in.BaseBuildRef != "" && in.BaseBuildRef != r.BuildRef {
			return nil, nativeProblem("IMAGE_INTEGRITY", "The image identity changed.", 409)
		}
		// Platform authorization, publication and reference checks precede this call.
		n.mu.Lock()
		for _, vm := range n.vms {
			if vm.image.build == r.BuildRef {
				n.mu.Unlock()
				return nil, nativeProblem("IMAGE_BUSY", "This image is in use.", 409)
			}
		}
		gone := filepath.Join(n.imagesDir(), ".released-"+prior.JobID)
		err = os.Rename(dir, gone)
		if err != nil {
			n.mu.Unlock()
			return nil, err
		}
		n.factory.mu.Lock()
		delete(n.factory.loaded, r.BuildRef)
		n.factory.mu.Unlock()
		n.mu.Unlock()
		return n.eraseReleasedImage(gone)
	}
	return &r, nil
}

func (n *Native) eraseReleasedImage(dir string) (*ImageReceipt, error) {
	if err := os.RemoveAll(dir); err != nil {
		return nil, err
	}
	return &ImageReceipt{}, syncNativeDirectory(n.imagesDir())
}

func (c *NativeImageConfig) sealAgent() string {
	if c.OutputAgentSHA256 != "" {
		return c.OutputAgentSHA256
	}
	return c.GuestAgentSHA256
}

func (c *NativeImageConfig) validAgents() bool {
	if c == nil || !nativeDigest.MatchString(c.GuestAgentSHA256) || c.OutputAgentSHA256 != "" && !nativeDigest.MatchString(c.OutputAgentSHA256) {
		return false
	}
	for _, list := range [][]string{c.LegacyGuestAgentSHA256, c.LegacyOutputAgentSHA256} {
		if len(list) > MaxLegacyAgentDigests {
			return false
		}
		for _, digest := range list {
			if !nativeDigest.MatchString(digest) {
				return false
			}
		}
	}
	return true
}

func (c *NativeImageConfig) trustsImageAgent(digest string) bool {
	if c == nil || !nativeDigest.MatchString(digest) {
		return false
	}
	if digest == c.GuestAgentSHA256 || digest == c.sealAgent() {
		return true
	}
	for _, legacy := range c.LegacyGuestAgentSHA256 {
		if legacy == digest {
			return true
		}
	}
	for _, legacy := range c.LegacyOutputAgentSHA256 {
		if legacy == digest {
			return true
		}
	}
	return false
}
