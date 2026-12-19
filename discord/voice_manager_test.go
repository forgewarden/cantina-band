package discord

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/cache"
	discordapi "github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/snowflake/v2"
)

func TestAutoDisconnectUsesConfiguredDelay(t *testing.T) {
	manager := NewVoiceManager(10 * time.Millisecond)
	guildID := snowflake.ID(1)
	state := manager.lockGuild(guildID, true)
	manager.startIdleTimer(nil, guildID, state, 0)
	state.mu.Unlock()

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		state := manager.lockGuild(guildID, false)
		if state == nil {
			return
		}
		state.mu.Unlock()
		time.Sleep(5 * time.Millisecond)
	}

	t.Fatal("guild was not disconnected after the configured delay")
}

type testVoiceConn struct {
	voice.Conn
	channelID snowflake.ID
}

func (c testVoiceConn) ChannelID() *snowflake.ID { return &c.channelID }

type recoveryConn struct {
	testVoiceConn
	closed   bool
	speakErr error
	udp      recoveryUDP
}

func (c *recoveryConn) Close(context.Context) { c.closed = true }
func (c *recoveryConn) Open(_ context.Context, id snowflake.ID, _, _ bool) error {
	c.channelID = id
	return nil
}
func (c *recoveryConn) SetSpeaking(context.Context, voice.SpeakingFlags) error { return c.speakErr }
func (c *recoveryConn) UDP() voice.UDPConn                                     { return &c.udp }

type recoveryUDP struct {
	voice.UDPConn
	frames     []byte
	failSecond bool
}

func (u *recoveryUDP) Write(p []byte) (int, error) {
	if u.failSecond && len(u.frames) == 1 {
		return 0, errors.New("closed network connection")
	}
	u.frames = append(u.frames, p...)
	return len(p), nil
}

type recoveryManager struct {
	voice.Manager
	old, fresh *recoveryConn
	joins      int
}

func (m *recoveryManager) CreateConn(snowflake.ID) voice.Conn {
	m.joins++
	if !m.old.closed {
		return m.old
	}
	return m.fresh
}

func TestVoiceRecovery(t *testing.T) {
	path := filepath.Join(t.TempDir(), "track.dca")
	if err := os.WriteFile(path, []byte{1, 0, 10, 1, 0, 20}, 0600); err != nil {
		t.Fatal(err)
	}
	notReady := errors.New("shard is not ready")
	for _, tc := range []struct {
		name             string
		oldErr, freshErr error
		want             []byte
	}{
		{"resume failed frame and continue queue", nil, nil, []byte{20, 10, 20}},
		{"retry speaking and continue queue", notReady, nil, []byte{10, 20, 10, 20}},
		{"retire after one retry", notReady, notReady, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			channel := snowflake.ID(4)
			old := &recoveryConn{testVoiceConn: testVoiceConn{channelID: channel}, speakErr: tc.oldErr}
			old.udp.failSecond = true
			fresh := &recoveryConn{speakErr: tc.freshErr}
			m := &recoveryManager{old: old, fresh: fresh}
			client := &bot.Client{VoiceManager: m, Caches: cache.New(cache.WithCaches(cache.FlagVoiceStates))}
			client.Caches.AddVoiceState(discordapi.VoiceState{GuildID: 1, UserID: 2, ChannelID: &channel})
			vm := NewVoiceManager(time.Hour)
			song := SongRequest{ChannelID: channel, RequestedBy: 2, FilePath: path}
			state := vm.lockGuild(1, true)
			state.conn = old
			state.current = newPlayback(song)
			state.queue = []SongRequest{song}
			state.mu.Unlock()
			vm.playQueue(client, 1, state, old, state.current)
			state.mu.Lock()
			defer state.mu.Unlock()
			state.stopIdleTimer()
			if m.joins != 1 || !old.closed || !slices.Equal(fresh.udp.frames, tc.want) {
				t.Fatalf("joins=%d closed=%t frames=%v", m.joins, old.closed, fresh.udp.frames)
			}
			if tc.freshErr != nil {
				if !fresh.closed || vm.guilds[1] != nil {
					t.Fatal("failed connection retained for next request")
				}
			} else if state.conn != fresh || fresh.closed {
				t.Fatal("healthy replacement was not retained")
			}
		})
	}
}

func TestPlaybackControlsRequireSameChannel(t *testing.T) {
	manager := NewVoiceManager(time.Minute)
	const guildID, playerID, otherUserID, channelID = snowflake.ID(1), snowflake.ID(2), snowflake.ID(3), snowflake.ID(4)
	client := &bot.Client{Caches: cache.New(cache.WithCaches(cache.FlagVoiceStates))}
	otherChannel := channelID + 1
	playerChannel := channelID
	client.Caches.AddVoiceState(discordapi.VoiceState{GuildID: guildID, UserID: playerID, ChannelID: &playerChannel})
	client.Caches.AddVoiceState(discordapi.VoiceState{GuildID: guildID, UserID: otherUserID, ChannelID: &otherChannel})

	song := SongRequest{ChannelID: channelID, RequestedBy: playerID}
	run := newPlayback(song)
	t.Cleanup(run.cancel)
	state := manager.lockGuild(guildID, true)
	state.conn = testVoiceConn{channelID: channelID}
	state.current = run
	state.queue = []SongRequest{song}
	state.mu.Unlock()

	if err := manager.CanSubmit(guildID, otherChannel); !errors.Is(err, errWrongVoiceChannel) {
		t.Fatalf("cross-channel play check: %v", err)
	}
	if _, _, err := manager.QueueSnapshot(client, guildID, otherUserID); !errors.Is(err, errWrongVoiceChannel) {
		t.Fatalf("cross-channel queue check: %v", err)
	}
	if err := manager.SkipSong(client, guildID, otherUserID); !errors.Is(err, errWrongVoiceChannel) {
		t.Fatalf("cross-channel skip: %v", err)
	}
	if _, err := manager.StopPlayback(client, guildID, otherUserID); !errors.Is(err, errWrongVoiceChannel) {
		t.Fatalf("cross-channel stop: %v", err)
	}

	for range 2 {
		if err := manager.SkipSong(client, guildID, playerID); err != nil {
			t.Fatal(err)
		}
	}
	if run.ctx.Err() == nil {
		t.Fatal("skip did not cancel the active playback")
	}
	if count, err := manager.StopPlayback(client, guildID, playerID); count != 1 || err != nil {
		t.Fatalf("stop cleared %d songs: %v", count, err)
	}
	if position, started, err := manager.SubmitSong(client, guildID, song); position != 1 || started || err != nil {
		t.Fatalf("new request before worker finished: position %d, started %t, err %v", position, started, err)
	}
	state = manager.lockGuild(guildID, false)
	defer state.mu.Unlock()
	if state.current != run || state.idleTimer != nil {
		t.Fatal("stop replaced the active worker or armed an idle timer before it finished")
	}
}
