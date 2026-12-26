package feedbuilder

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCachedMismatch(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "pkg.ipk")

	data := []byte("package-bytes")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}

	sum := sha256.Sum256(data)
	hexSum := hex.EncodeToString(sum[:])

	cases := []struct {
		name     string
		rf       remoteFile
		mismatch bool
	}{
		{"no metadata", remoteFile{url: "u"}, false},
		{"size match", remoteFile{url: "u", size: int64(len(data))}, false},
		{"size mismatch", remoteFile{url: "u", size: 999}, true},
		{"sha match", remoteFile{url: "u", sha256: hexSum}, false},
		{"sha match uppercase", remoteFile{url: "u", sha256: "ABC"}, true},
		{"sha mismatch", remoteFile{url: "u", sha256: "deadbeef"}, true},
		{"both match", remoteFile{url: "u", size: int64(len(data)), sha256: hexSum}, false},
	}
	for _, tcase := range cases {
		got, err := cachedMismatch(path, tcase.rf)
		if err != nil {
			t.Fatalf("%s: %v", tcase.name, err)
		}

		if (got != "") != tcase.mismatch {
			t.Errorf("%s: mismatch=%q, want mismatch=%v", tcase.name, got, tcase.mismatch)
		}
	}
}

func TestCacheRefresh(t *testing.T) {
	t.Parallel()

	const (
		previous = "old package"
		download = "new package"
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(download))
	}))
	defer srv.Close()

	cache, err := newCache(t.TempDir(), newClient(), true)
	if err != nil {
		t.Fatal(err)
	}

	path := cache.pathFor(srv.URL)
	if err := os.WriteFile(path, []byte(previous), 0o600); err != nil {
		t.Fatal(err)
	}

	sum := sha256.Sum256([]byte(download))
	valid := remoteFile{url: srv.URL, size: int64(len(download)), sha256: hex.EncodeToString(sum[:])}
	wrongSize, wrongHash := valid, valid
	wrongSize.size++
	wrongHash.sha256 = strings.Repeat("0", sha256.Size*2)

	for _, test := range []struct {
		name     string
		file     remoteFile
		wantErr  error
		wantPath string
		wantData string
	}{
		{"wrong size", wrongSize, errDownload, "", previous},
		{"wrong checksum", wrongHash, errDownload, "", previous},
		{"verified", valid, nil, path, download},
	} {
		got, err := cache.get(t.Context(), test.file)
		if !errors.Is(err, test.wantErr) || got != test.wantPath {
			t.Errorf("%s: got %q, %v, want %q, %v", test.name, got, err, test.wantPath, test.wantErr)
		}

		if data, err := os.ReadFile(path); err != nil || string(data) != test.wantData {
			t.Errorf("%s: cache contains %q, %v, want %q", test.name, data, err, test.wantData)
		}

		if entries, err := os.ReadDir(cache.dir); err != nil || len(entries) != 1 {
			t.Errorf("%s: unexpected cache contents %v, %v", test.name, entries, err)
		}
	}
}

func TestOnlyMatch(t *testing.T) {
	t.Parallel()

	cases := []struct {
		only      []string
		typ, name string
		want      bool
	}{
		{[]string{tTypeSDK}, tTypeSDK, "amneziawg-src", true},
		{[]string{"sdk*"}, tTypeGithub, "sdk-tools", true},    // name match counts too
		{[]string{tTypeSDK}, tTypeGithub, "sdk-tools", false}, // no glob -> exact only
		{[]string{"amnezia*"}, tTypeSDK, "amneziawg-src", true},
		{[]string{tTypeGithub, "html"}, "feed", "upstream", false},
		{[]string{"ssclash"}, tTypeGithub, "ssclash", true},
	}
	for _, c := range cases {
		if got := onlyMatch(c.only, c.typ, c.name); got != c.want {
			t.Errorf("onlyMatch(%v, %q, %q) = %v, want %v", c.only, c.typ, c.name, got, c.want)
		}
	}
}

func TestCacheGC(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()

	cache, err := newCache(dir, nil, false)
	if err != nil {
		t.Fatal(err)
	}

	write := func(rel string) string {
		path := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}

		return path
	}
	usedDL := cache.pathFor("https://example.com/new.ipk")
	write(filepath.Base(usedDL))
	staleDL := write(filepath.Base(cache.pathFor("https://example.com/old.ipk")))
	legacyTemp := write(filepath.Base(usedDL) + ".tmp")
	staleTemp := write(filepath.Base(usedDL) + ".tmp-12345")
	foreignTemp := write(filepath.Base(usedDL) + ".tmp-backup")
	usedBuilt := write("built/mihomo_1.2-1_all.ipk")
	staleBuilt := write("built/mihomo_1.1-1_all.apk")
	staleUpx := write("upx/" + strings.Repeat("a", 64))
	foreign := write("notes.txt") // not a cache entry: never touched
	usedSDK := filepath.Join(dir, tTypeSDK, "awg", "official", tRel25125, "mediatek-filogic")
	// A second build can finish while a refresh is still compiling.
	activeID := write("sdk/batch/" + strings.Repeat("b", 64) + "/24.10.7/.sdk-12345/output/cid")

	write("sdk/awg/official/25.12.5/mediatek-filogic/kmod.apk")
	write("sdk/awg/official/24.10.6/ramips-mt7621/kmod.ipk")

	cache.mark(usedDL)
	cache.mark(usedBuilt)
	cache.mark(usedSDK)

	removed, freed, err := cache.gc()
	if err != nil {
		t.Fatal(err)
	}

	if removed != 6 || freed != 6 {
		t.Errorf("gc removed %d entries / %d bytes, want 6 / 6", removed, freed)
	}

	for _, p := range []string{usedDL, usedBuilt, foreign, foreignTemp, activeID, filepath.Join(usedSDK, "kmod.apk")} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s should survive: %v", p, err)
		}
	}

	staleSDK := filepath.Join(dir, tTypeSDK, "awg", "official", tRel24106)
	for _, p := range []string{staleDL, legacyTemp, staleTemp, staleBuilt, staleUpx, staleSDK} {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("%s should be removed", p)
		}
	}
}
