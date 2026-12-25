package vendor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveAssets(t *testing.T) {
	dir := t.TempDir()
	assets := filepath.Join(dir, "assets")
	if err := os.MkdirAll(filepath.Join(assets, "faces"), 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(assets, "nova.png"), []byte("png"), 0o644)
	os.WriteFile(filepath.Join(assets, "faces", "kai.jpg"), []byte("jpg"), 0o644)
	os.WriteFile(filepath.Join(dir, "outside.png"), []byte("private"), 0o644)
	os.MkdirAll(filepath.Join(assets, "folder.png"), 0o755)

	with := func(name string) Settings {
		return Settings{InfiniteTalk: InfiniteTalkSettings{FaceImage: name}}
	}

	got, err := ResolveAssets(assets, with("nova.png"))
	if err != nil || got.InfiniteTalk.FaceImage != filepath.Join(assets, "nova.png") {
		t.Fatalf("nova.png: %q, %v", got.InfiniteTalk.FaceImage, err)
	}
	if got, err := ResolveAssets(assets, with("faces/kai.jpg")); err != nil || !strings.HasSuffix(got.InfiniteTalk.FaceImage, "kai.jpg") {
		t.Errorf("faces/kai.jpg: %q, %v", got.InfiniteTalk.FaceImage, err)
	}
	if got, err := ResolveAssets(assets, with("")); err != nil || got.InfiniteTalk.FaceImage != "" {
		t.Errorf("empty: %q, %v", got.InfiniteTalk.FaceImage, err)
	}

	for _, bad := range []string{"../outside.png", filepath.Join(dir, "outside.png"), "missing.png", "folder.png", "nova.txt"} {
		if _, err := ResolveAssets(assets, with(bad)); err == nil {
			t.Errorf("%q: expected an error", bad)
		}
	}

	// A link inside the assets folder that points outside it is refused.
	link := filepath.Join(assets, "link.png")
	if err := os.Symlink(filepath.Join(dir, "outside.png"), link); err != nil {
		t.Logf("skipping the symlink case: %v", err)
	} else if _, err := ResolveAssets(assets, with("link.png")); err == nil {
		t.Error("a symlink escaping the assets folder was accepted")
	}
}
