package discord

import (
	"context"
	"errors"
	"strings"
	"sync"
)

type resolvedTrack struct {
	filename string
	title    string
}

type queryLock struct {
	mu   sync.Mutex
	refs int
}

// songResolver remembers requests whose downloaded filenames do not resemble
// the original query (for example, a video URL). The library remains the source
// of truth: cached entries must still point to a regular file.
type songResolver struct {
	dir        string
	downloader TrackDownloader
	mu         sync.Mutex
	tracks     map[string]resolvedTrack
	locks      map[string]*queryLock
}

func newSongResolver(dir string, downloader TrackDownloader) *songResolver {
	return &songResolver{
		dir: dir, downloader: downloader,
		tracks: make(map[string]resolvedTrack),
		locks:  make(map[string]*queryLock),
	}
}

func (r *songResolver) resolve(query string, onDownload func()) (string, string, error) {
	key := strings.ToLower(strings.TrimSpace(query))
	r.mu.Lock()
	lock := r.locks[key]
	if lock == nil {
		lock = &queryLock{}
		r.locks[key] = lock
	}
	lock.refs++
	r.mu.Unlock()

	lock.mu.Lock()
	defer func() {
		lock.mu.Unlock()
		r.mu.Lock()
		lock.refs--
		if lock.refs == 0 {
			delete(r.locks, key)
		}
		r.mu.Unlock()
	}()

	r.mu.Lock()
	cached, ok := r.tracks[key]
	r.mu.Unlock()
	if ok {
		path, title, err := downloadedSong(r.dir, cached.filename, cached.title)
		if err == nil {
			return path, title, nil
		}
		r.mu.Lock()
		delete(r.tracks, key)
		r.mu.Unlock()
	}

	path, title, err := fuzzyFindSong(r.dir, query)
	if !errors.Is(err, ErrSongNotFound) || r.downloader == nil {
		return path, title, err
	}

	if onDownload != nil {
		onDownload()
	}
	filename, title, err := r.downloader.Download(context.Background(), query)
	if err != nil {
		return "", "", err
	}
	path, title, err = downloadedSong(r.dir, filename, title)
	if err != nil {
		return "", "", err
	}
	r.mu.Lock()
	r.tracks[key] = resolvedTrack{filename: filename, title: title}
	r.mu.Unlock()
	return path, title, nil
}
