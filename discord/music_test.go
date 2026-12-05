package discord

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestFuzzyFindSongReportsLocalMiss(t *testing.T) {
	library := t.TempDir()

	_, _, err := fuzzyFindSong(library, "missing")
	if !errors.Is(err, ErrSongNotFound) {
		t.Fatalf("expected ErrSongNotFound, got %v", err)
	}
}

func TestLibraryRejectsSymlink(t *testing.T) {
	library := t.TempDir()
	target := filepath.Join(t.TempDir(), "outside.dca")
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(library, "link.dca")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("could not create symlink: %v", err)
	}
	if _, _, err := fuzzyFindSong(library, "link"); !errors.Is(err, ErrSongNotFound) {
		t.Fatalf("expected local lookup to ignore symlinks, got %v", err)
	}
	if file, err := openTrack(link); err == nil {
		file.Close()
		t.Fatal("playback opened a symlink")
	}
}

func TestReadOpusFrame(t *testing.T) {
	frame := make([]byte, maxOpusFrameBytes)
	reader := bytes.NewReader([]byte{2, 0, 10, 20})
	if n, err := readOpusFrame(reader, frame); err != nil || !bytes.Equal(frame[:n], []byte{10, 20}) {
		t.Fatalf("unexpected frame %v: %v", frame[:n], err)
	}
	if _, err := readOpusFrame(reader, frame); err != io.EOF {
		t.Fatalf("expected end of track, got %v", err)
	}
	if _, err := readOpusFrame(bytes.NewReader([]byte{2}), frame); err != io.ErrUnexpectedEOF {
		t.Fatalf("expected truncated frame header error, got %v", err)
	}
	if _, err := readOpusFrame(bytes.NewReader([]byte{2, 0}), frame); err == nil || err == io.EOF {
		t.Fatalf("expected truncated frame body error, got %v", err)
	}
}

func TestFuzzyFindSongReturnsLocalTrack(t *testing.T) {
	library := t.TempDir()
	filePath := filepath.Join(library, "Cantina Band.dca")
	if err := os.WriteFile(filePath, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	gotPath, gotName, err := fuzzyFindSong(library, "cantina")
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != filePath || gotName != "Cantina Band" {
		t.Fatalf("unexpected match: %q, %q", gotPath, gotName)
	}
}

func TestDownloadedSongRequiresPublishedLibraryFile(t *testing.T) {
	library := t.TempDir()
	filename := "Cantina Band [abc123].dca"
	if err := os.WriteFile(filepath.Join(library, filename), []byte("dca"), 0o600); err != nil {
		t.Fatal(err)
	}

	filePath, title, err := downloadedSong(library, filename, "Cantina Band")
	if err != nil {
		t.Fatal(err)
	}
	if filePath != filepath.Join(library, filename) || title != "Cantina Band" {
		t.Fatalf("unexpected resolved song: %q, %q", filePath, title)
	}

	if _, _, err := downloadedSong(library, "../escape.dca", "Escape"); err == nil {
		t.Fatal("expected path traversal filename to be rejected")
	}
}
