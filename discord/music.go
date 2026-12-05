package discord

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/lithammer/fuzzysearch/fuzzy"
)

var ErrSongNotFound = errors.New("song not found")

const (
	maxOpusFrameBytes = 4096
	maxTrackBytes     = 256 << 20
)

func fuzzyFindSong(musicDir string, songName string) (string, string, error) {
	fileMap := map[string]string{}

	musicDir = musicDir + "/"

	files, err := os.ReadDir(musicDir)
	if err != nil {
		return "", "", err
	}

	// Look for .dca files only
	for _, file := range files {
		fileName := file.Name()
		if file.Type().IsRegular() && strings.HasSuffix(fileName, ".dca") {
			fileKey := strings.TrimSuffix(fileName, ".dca")
			fileMap[fileKey] = fileName
		}
	}

	if len(fileMap) == 0 {
		return "", "", fmt.Errorf("%w: no .dca files in music directory", ErrSongNotFound)
	}

	keys := make([]string, 0, len(fileMap))
	for k := range fileMap {
		keys = append(keys, k)
	}

	matches := fuzzy.RankFindFold(songName, keys)
	sort.Sort(matches)

	if len(matches) == 0 {
		return "", "", ErrSongNotFound
	}

	bestMatch := matches[0].Target
	filePath := musicDir + fileMap[bestMatch]

	return filePath, bestMatch, nil
}

func downloadedSong(libraryDir, filename, title string) (string, string, error) {
	if filename == "" || filepath.Base(filename) != filename || filepath.Ext(filename) != ".dca" {
		return "", "", fmt.Errorf("downloader returned invalid filename %q", filename)
	}

	filePath := filepath.Join(libraryDir, filename)
	info, err := os.Lstat(filePath)
	if err != nil {
		return "", "", fmt.Errorf("downloaded song is unavailable: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return "", "", fmt.Errorf("downloaded song %q is not a regular file", filename)
	}
	if title == "" {
		title = filename[:len(filename)-len(filepath.Ext(filename))]
	}
	return filePath, title, nil
}

func openTrack(path string) (*os.File, error) {
	file, err := openLibraryFile(filepath.Dir(path), filepath.Base(path))
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	switch {
	case err != nil:
	case !info.Mode().IsRegular():
		err = errors.New("track is not a regular file")
	case info.Size() > maxTrackBytes:
		err = errors.New("track file is too large")
	default:
		return file, nil
	}
	file.Close()
	return nil, err
}

func readOpusFrame(reader io.Reader, frame []byte) (int, error) {
	var size [2]byte
	if _, err := io.ReadFull(reader, size[:]); err != nil {
		return 0, err
	}
	length := int(binary.LittleEndian.Uint16(size[:]))
	if length == 0 || length > len(frame) {
		return 0, fmt.Errorf("invalid Opus frame length %d", length)
	}
	n, err := io.ReadFull(reader, frame[:length])
	if err != nil {
		return 0, fmt.Errorf("read Opus frame: %w", err)
	}
	return n, nil
}
