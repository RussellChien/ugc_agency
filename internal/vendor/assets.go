package vendor

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// imageExts are the face image types vendors accept.
var imageExts = map[string]bool{".png": true, ".jpg": true, ".jpeg": true, ".webp": true}

// CheckFaceImageName checks a face image name as stored for a creator in the
// app: empty, or a file inside the assets folder (no absolute path, no "..")
// with an image extension. The image is uploaded to a vendor, so this keeps
// any other file on the machine from being sent.
func CheckFaceImageName(name string) error {
	if name == "" {
		return nil
	}
	if !filepath.IsLocal(name) {
		return fmt.Errorf("face image must be a file inside the assets folder, like nova.png (not %q)", name)
	}
	if !imageExts[strings.ToLower(filepath.Ext(name))] {
		return fmt.Errorf("face image must be a .png, .jpg or .webp file (not %q)", name)
	}
	return nil
}

// ResolveAssets returns s with its face image name turned into a path under
// assetsDir, after checking the name and that the file exists there as a
// regular file. os.Root refuses any path, symbolic links included, that
// leads outside assetsDir.
func ResolveAssets(assetsDir string, s Settings) (Settings, error) {
	name := s.InfiniteTalk.FaceImage
	if name == "" {
		return s, nil
	}
	if err := CheckFaceImageName(name); err != nil {
		return s, err
	}
	root, err := os.OpenRoot(assetsDir)
	if err != nil {
		return s, fmt.Errorf("assets folder: %w", err)
	}
	defer root.Close()
	fi, err := root.Stat(name)
	if err != nil {
		return s, fmt.Errorf("face image %s not found in the assets folder (%s): %w", name, assetsDir, err)
	}
	if !fi.Mode().IsRegular() {
		return s, fmt.Errorf("face image %s is not a regular file", name)
	}
	s.InfiniteTalk.FaceImage = filepath.Join(assetsDir, name)
	return s, nil
}
