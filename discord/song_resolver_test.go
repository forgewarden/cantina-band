package discord

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

type countingDownloader struct {
	mu       sync.Mutex
	calls    int
	dir      string
	filename string
}

func (d *countingDownloader) Download(_ context.Context, _ string) (string, string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls++
	if err := os.WriteFile(filepath.Join(d.dir, d.filename), []byte("dca"), 0o600); err != nil {
		return "", "", err
	}
	return d.filename, "Cantina Band", nil
}

func (d *countingDownloader) count() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.calls
}

func TestSongResolverReusesDownloadedRequest(t *testing.T) {
	dir := t.TempDir()
	d := &countingDownloader{dir: dir, filename: "Cantina Band [abc123].dca"}
	r := newSongResolver(dir, d)
	query := "https://example.com/watch?v=abc123"
	notifications := 0
	for _, request := range []string{query, query, "HTTPS://EXAMPLE.COM/WATCH?V=ABC123"} {
		path, title, err := r.resolve(request, func() { notifications++ })
		if err != nil {
			t.Fatal(err)
		}
		if path != filepath.Join(dir, d.filename) || title != "Cantina Band" {
			t.Fatalf("unexpected resolved track: %q, %q", path, title)
		}
	}
	if got := d.count(); got != 1 {
		t.Fatalf("downloaded %d times; want 1", got)
	}
	if notifications != 1 {
		t.Fatalf("announced %d downloads; want 1", notifications)
	}

	if err := os.Remove(filepath.Join(dir, d.filename)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.resolve(query, nil); err != nil {
		t.Fatal(err)
	}
	if got := d.count(); got != 2 {
		t.Fatalf("downloaded %d times after file removal; want 2", got)
	}
}

func TestSongResolverConcurrentRequestsDownloadOnce(t *testing.T) {
	dir := t.TempDir()
	d := &countingDownloader{dir: dir, filename: "Cantina Band [abc123].dca"}
	r := newSongResolver(dir, d)
	const requests = 20
	var wg sync.WaitGroup
	for range requests {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, _, err := r.resolve("https://example.com/watch?v=abc123", nil); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if got := d.count(); got != 1 {
		t.Fatalf("downloaded %d times; want 1", got)
	}
}

func TestSongResolverUsesLocalTrackWithoutDownloader(t *testing.T) {
	dir := t.TempDir()
	d := &countingDownloader{dir: dir, filename: "unused.dca"}
	if err := os.WriteFile(filepath.Join(dir, "Cantina Band.dca"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r := newSongResolver(dir, d)
	if _, _, err := r.resolve("cantina", nil); err != nil {
		t.Fatal(err)
	}
	if got := d.count(); got != 0 {
		t.Fatalf("downloaded local track %d times", got)
	}
}
