package discord

import (
	"errors"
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
