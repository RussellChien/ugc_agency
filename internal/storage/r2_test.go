package storage

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPutUploadsAndReturnsSignedLink(t *testing.T) {
	var gotMethod, gotPath, gotType, gotBody, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath, gotType, gotAuth = r.Method, r.URL.Path, r.Header.Get("Content-Type"), r.Header.Get("Authorization")
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	file := filepath.Join(t.TempDir(), "face.png")
	if err := os.WriteFile(file, []byte("png-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	r2, err := NewR2(context.Background(), R2Config{
		AccessKeyID: "AKID", SecretAccessKey: "secret", Bucket: "ugc-bakeoff",
		Endpoint: srv.URL, PathStyle: true, LinkTTL: 30 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	link, err := r2.Put(context.Background(), "bakeoff/face.png", file, "image/png")
	if err != nil {
		t.Fatal(err)
	}
	if gotMethod != http.MethodPut || gotPath != "/ugc-bakeoff/bakeoff/face.png" || gotType != "image/png" || !strings.Contains(gotBody, "png-bytes") {
		t.Errorf("upload got %s %s type=%q body=%q", gotMethod, gotPath, gotType, gotBody)
	}
	if !strings.HasPrefix(gotAuth, "AWS4-HMAC-SHA256 Credential=AKID/") || !strings.Contains(gotAuth, "/auto/s3/") {
		t.Errorf("upload not signed for region auto: %q", gotAuth)
	}
	u, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if u.Path != "/ugc-bakeoff/bakeoff/face.png" || q.Get("X-Amz-Expires") != "1800" || q.Get("X-Amz-Signature") == "" {
		t.Errorf("link = %s", link)
	}
}

func TestNewR2Validates(t *testing.T) {
	ctx := context.Background()
	if _, err := NewR2(ctx, R2Config{AccountID: "a"}); err == nil {
		t.Error("expected error for missing bucket")
	}
	if _, err := NewR2(ctx, R2Config{Bucket: "b"}); err == nil {
		t.Error("expected error for missing account id")
	}
	if _, err := NewR2(ctx, R2Config{AccountID: "a", Bucket: "b", LinkTTL: 8 * 24 * time.Hour}); err == nil {
		t.Error("expected error for TTL over 7 days")
	}
	r2, err := NewR2(ctx, R2Config{AccountID: "acct", Bucket: "b", AccessKeyID: "k", SecretAccessKey: "s"})
	if err != nil {
		t.Fatal(err)
	}
	link, err := r2.Link(ctx, "x.mp3")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(link, "acct.r2.cloudflarestorage.com") {
		t.Errorf("link %s does not use the account's R2 endpoint", link)
	}
}
