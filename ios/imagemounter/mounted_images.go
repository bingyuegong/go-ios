package imagemounter

import (
	"errors"
	"fmt"

	"github.com/bingyuegong/go-ios/ios"
	"github.com/bingyuegong/go-ios/ios/golog"
)

// MountedImage describes one developer disk image that is currently mounted on the device.
type MountedImage struct {
	// Type is the image type of the mounter that reported it: "Developer" (iOS < 17) or "Personalized" (iOS 17+).
	Type string
	// MountPath is where the image is mounted on the device, e.g. /System/Developer.
	MountPath string
	// Version is the personalized image version reported by the device, e.g. 651.32. Empty for classic images.
	Version string
	// BuildVersion is the OS build the personalized image belongs to, e.g. 27B52. Empty for classic images.
	BuildVersion string
	// Signature is the image signature returned by LookupImage.
	// Some systems (observed on iOS 27) mount the image but return an empty signature list from LookupImage;
	// such images are discovered through CopyDevices and have no signature.
	Signature []byte
}

// ErrIncompleteImageList is returned by MountedImages together with the list it could determine when the CopyDevices
// cross-check failed. The list is then only as reliable as LookupImage, which misses mounted images on iOS 27, so
// callers must not report "no image" with certainty. Callers that can live with that use the returned list.
var ErrIncompleteImageList = errors.New("mounted image list may be incomplete")

// commandCopyDevices lists everything the mobile_image_mounter service has mounted.
const commandCopyDevices = "CopyDevices"

// copyDevices asks the device for the list of mounted disk images (CopyDevices).
//
// LookupImage is not reliable for personalized images: on iOS 27 it returns an empty ImageSignature although the
// image is mounted, while CopyDevices still lists it. Only call this on iOS 17+: very old mounters hang up the
// connection when they receive a command they do not know.
func copyDevices(prw ios.PlistCodecReadWriter) ([]map[string]interface{}, error) {
	err := prw.Write(map[string]interface{}{"Command": commandCopyDevices})
	if err != nil {
		return nil, fmt.Errorf("copyDevices: failed to write command '%s': %w", commandCopyDevices, err)
	}
	var resp map[string]interface{}
	err = prw.Read(&resp)
	if err != nil {
		return nil, fmt.Errorf("copyDevices: failed to read response for '%s': %w", commandCopyDevices, err)
	}
	return parseCopyDevices(resp)
}

// parseCopyDevices extracts the EntryList of a CopyDevices response.
func parseCopyDevices(resp map[string]interface{}) ([]map[string]interface{}, error) {
	if deviceError, ok := resp["Error"]; ok {
		return nil, fmt.Errorf("copyDevices: device responded with error: %v", deviceError)
	}
	raw, ok := resp["EntryList"]
	if !ok {
		return nil, fmt.Errorf("copyDevices: response has no EntryList: %+v", resp)
	}
	list, ok := raw.([]interface{})
	if !ok {
		return nil, fmt.Errorf("copyDevices: unexpected EntryList type %T", raw)
	}
	entries := make([]map[string]interface{}, 0, len(list))
	for _, item := range list {
		if entry, ok := item.(map[string]interface{}); ok {
			entries = append(entries, entry)
		}
	}
	return entries, nil
}

// personalizedDeveloperImages filters CopyDevices entries down to mounted personalized developer disk images.
func personalizedDeveloperImages(entries []map[string]interface{}) []MountedImage {
	var result []MountedImage
	for _, entry := range entries {
		if t, _ := entry["DiskImageType"].(string); t != "Personalized" {
			continue
		}
		// Other personalized image types (not the developer disk image) must not count as a developer image.
		if pt, ok := entry["PersonalizedImageType"].(string); ok && pt != "" && pt != "DeveloperDiskImage" {
			continue
		}
		// IsMounted is missing on some systems; only an explicit false means "not mounted".
		if mounted, ok := entry["IsMounted"].(bool); ok && !mounted {
			continue
		}
		image := MountedImage{Type: "Personalized"}
		image.MountPath, _ = entry["MountPath"].(string)
		image.Version, _ = entry["PersonalizedImageVersion"].(string)
		if info, ok := entry["PersonalizedImageVersionInfo"].(map[string]interface{}); ok {
			image.BuildVersion, _ = info["ProductBuildVersion"].(string)
		}
		result = append(result, image)
	}
	return result
}

// mergeMountedImages combines the signatures from LookupImage with the CopyDevices result.
// Signatures win when present (and are enriched with the details of the first CopyDevices entry);
// otherwise every CopyDevices entry is reported without a signature.
func mergeMountedImages(imageType string, signatures [][]byte, fromCopyDevices []MountedImage) []MountedImage {
	if len(signatures) == 0 {
		return fromCopyDevices
	}
	result := make([]MountedImage, 0, len(signatures))
	for _, sig := range signatures {
		image := MountedImage{Type: imageType, Signature: sig}
		if len(fromCopyDevices) > 0 {
			image.MountPath = fromCopyDevices[0].MountPath
			image.Version = fromCopyDevices[0].Version
			image.BuildVersion = fromCopyDevices[0].BuildVersion
		}
		result = append(result, image)
	}
	return result
}

// MountedImages returns the mounted developer disk images, including the ones LookupImage does not report.
// It returns ErrIncompleteImageList (wrapped) with the best-known list if the CopyDevices cross-check failed.
func (p PersonalizedDeveloperDiskImageMounter) MountedImages() ([]MountedImage, error) {
	signatures, err := p.ListImages()
	if err != nil {
		return nil, err
	}
	entries, err := copyDevices(p.plistRw)
	if err != nil {
		// Fall back to what LookupImage said: the signature list is still valid, it just may be incomplete.
		golog.Debug("CopyDevices failed, using LookupImage result only", "module", logModule, "udid", p.entry.Properties.SerialNumber, "err", err)
		return mergeMountedImages("Personalized", signatures, nil), fmt.Errorf("%w: %v", ErrIncompleteImageList, err)
	}
	return mergeMountedImages("Personalized", signatures, personalizedDeveloperImages(entries)), nil
}

// MountedImages returns the mounted developer disk image of a classic (iOS < 17) device.
func (conn *DeveloperDiskImageMounter) MountedImages() ([]MountedImage, error) {
	signatures, err := conn.ListImages()
	if err != nil {
		return nil, err
	}
	result := make([]MountedImage, 0, len(signatures))
	for _, sig := range signatures {
		result = append(result, MountedImage{Type: "Developer", MountPath: "/Developer", Signature: sig})
	}
	return result, nil
}

// checkDeviceResponse turns an Error / DetailedError in a mobile_image_mounter response into a Go error.
func checkDeviceResponse(command string, resp map[string]interface{}) error {
	deviceError, ok := resp["Error"]
	if !ok {
		return nil
	}
	if detail, ok := resp["DetailedError"]; ok {
		return fmt.Errorf("%s: device responded with error %v: %v", command, deviceError, detail)
	}
	return fmt.Errorf("%s: device responded with error: %v", command, deviceError)
}

// unmountImage sends UnmountImage for mountPath and returns the error the device reports, if any.
// Previously the response was never read, so a refused unmount (for example "Failed to unload launchd jobs"
// while the developer services are in use) was reported as success.
func unmountImage(prw ios.PlistCodecReadWriter, mountPath string, udid string) error {
	req := map[string]interface{}{
		"Command":   "UnmountImage",
		"MountPath": mountPath,
	}
	// The classic (iOS < 17) mounter has no device entry in scope, so there is no udid to log for it.
	attrs := []any{"module", logModule}
	if udid != "" {
		attrs = append(attrs, "udid", udid)
	}
	golog.Debug("sending", append(attrs, "request", req)...)
	if err := prw.Write(req); err != nil {
		return err
	}
	var resp map[string]interface{}
	if err := prw.Read(&resp); err != nil {
		return fmt.Errorf("UnmountImage: failed to read response: %w", err)
	}
	golog.Debug("unmount response", append(attrs, "response", resp)...)
	return checkDeviceResponse("UnmountImage", resp)
}
