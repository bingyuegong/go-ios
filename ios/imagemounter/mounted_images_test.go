package imagemounter

import (
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// entry copied from a real iOS 27.2.1 device (iPhone 14 Plus) where LookupImage returned no signature.
func ios27Entry() map[string]interface{} {
	return map[string]interface{}{
		"BackingImage":             "/private/var/db/com.apple.security.cryptexd/codex.system/cryptex/com.apple.MobileAsset.DDI/gdmg",
		"DeviceNode":               "/dev/disk4s1",
		"DeviceType":               "DiskImage",
		"DiskImageType":            "Personalized",
		"FilesystemType":           "apfs",
		"IsMounted":                true,
		"IsReadOnly":               true,
		"MountPath":                "/System/Developer",
		"PersonalizedImageType":    "DeveloperDiskImage",
		"PersonalizedImageVersion": "651.32",
		"PersonalizedImageVersionInfo": map[string]interface{}{
			"BuildVersion":        "189",
			"Platform":            "iOS",
			"ProductBuildVersion": "27B52",
		},
	}
}

func TestParseCopyDevices(t *testing.T) {
	t.Run("entry list", func(t *testing.T) {
		entries, err := parseCopyDevices(map[string]interface{}{
			"EntryList": []interface{}{ios27Entry(), "not a dict"},
			"Status":    "Complete",
		})
		require.NoError(t, err)
		assert.Len(t, entries, 1, "non-dict items are skipped")
	})
	t.Run("empty list is valid", func(t *testing.T) {
		entries, err := parseCopyDevices(map[string]interface{}{"EntryList": []interface{}{}})
		require.NoError(t, err)
		assert.Empty(t, entries)
	})
	t.Run("device error", func(t *testing.T) {
		_, err := parseCopyDevices(map[string]interface{}{"Error": "UnknownCommand"})
		assert.ErrorContains(t, err, "UnknownCommand")
	})
	t.Run("missing entry list", func(t *testing.T) {
		_, err := parseCopyDevices(map[string]interface{}{"Status": "Complete"})
		assert.Error(t, err)
	})
	t.Run("wrong entry list type", func(t *testing.T) {
		_, err := parseCopyDevices(map[string]interface{}{"EntryList": "x"})
		assert.Error(t, err)
	})
}

func TestPersonalizedDeveloperImages(t *testing.T) {
	t.Run("ios27 mounted image without signature", func(t *testing.T) {
		images := personalizedDeveloperImages([]map[string]interface{}{ios27Entry()})
		require.Len(t, images, 1)
		assert.Equal(t, "Personalized", images[0].Type)
		assert.Equal(t, "/System/Developer", images[0].MountPath)
		assert.Equal(t, "651.32", images[0].Version)
		assert.Equal(t, "27B52", images[0].BuildVersion)
		assert.Empty(t, images[0].Signature)
	})
	t.Run("not mounted entry is ignored", func(t *testing.T) {
		e := ios27Entry()
		e["IsMounted"] = false
		assert.Empty(t, personalizedDeveloperImages([]map[string]interface{}{e}))
	})
	t.Run("missing IsMounted counts as mounted", func(t *testing.T) {
		e := ios27Entry()
		delete(e, "IsMounted")
		assert.Len(t, personalizedDeveloperImages([]map[string]interface{}{e}), 1)
	})
	t.Run("other disk image type is ignored", func(t *testing.T) {
		e := ios27Entry()
		e["DiskImageType"] = "Cryptex"
		assert.Empty(t, personalizedDeveloperImages([]map[string]interface{}{e}))
	})
	t.Run("other personalized image type is ignored", func(t *testing.T) {
		e := ios27Entry()
		e["PersonalizedImageType"] = "Cryptex"
		assert.Empty(t, personalizedDeveloperImages([]map[string]interface{}{e}))
	})
	t.Run("no entries means no image", func(t *testing.T) {
		assert.Empty(t, personalizedDeveloperImages(nil))
	})
}

func TestMergeMountedImages(t *testing.T) {
	fromCopy := personalizedDeveloperImages([]map[string]interface{}{ios27Entry()})

	t.Run("nothing anywhere is none", func(t *testing.T) {
		assert.Empty(t, mergeMountedImages("Personalized", nil, nil))
	})
	t.Run("LookupImage empty but CopyDevices has it (iOS 27)", func(t *testing.T) {
		got := mergeMountedImages("Personalized", nil, fromCopy)
		require.Len(t, got, 1)
		assert.Equal(t, "27B52", got[0].BuildVersion)
	})
	t.Run("signature wins and is enriched", func(t *testing.T) {
		got := mergeMountedImages("Personalized", [][]byte{{0xab, 0xcd}}, fromCopy)
		require.Len(t, got, 1)
		assert.Equal(t, []byte{0xab, 0xcd}, got[0].Signature)
		assert.Equal(t, "/System/Developer", got[0].MountPath)
	})
	t.Run("signature without CopyDevices data", func(t *testing.T) {
		got := mergeMountedImages("Developer", [][]byte{{0x01}}, nil)
		require.Len(t, got, 1)
		assert.Equal(t, "Developer", got[0].Type)
		assert.Empty(t, got[0].MountPath)
	})
}

func TestCheckDeviceResponse(t *testing.T) {
	assert.NoError(t, checkDeviceResponse("UnmountImage", map[string]interface{}{"Status": "Complete"}))
	assert.NoError(t, checkDeviceResponse("UnmountImage", map[string]interface{}{}))

	err := checkDeviceResponse("UnmountImage", map[string]interface{}{
		"Error":         "InternalError",
		"DetailedError": "Failed to unmount /System/Developer: Failed to unload launchd jobs.",
	})
	require.Error(t, err)
	assert.ErrorContains(t, err, "InternalError")
	assert.ErrorContains(t, err, "Failed to unload launchd jobs")

	err = checkDeviceResponse("MountImage", map[string]interface{}{"Error": "ImageMountFailed"})
	require.Error(t, err)
	assert.ErrorContains(t, err, "ImageMountFailed")
}

func TestErrIncompleteImageList(t *testing.T) {
	err := fmt.Errorf("%w: %v", ErrIncompleteImageList, "boom")
	assert.True(t, errors.Is(err, ErrIncompleteImageList))
	assert.False(t, errors.Is(errors.New("other"), ErrIncompleteImageList))
}
