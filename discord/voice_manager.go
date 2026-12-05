package discord

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"slices"
	"sync"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/snowflake/v2"
)

const (
	MaxQueueSize        = 10
	voiceJoinTimeout    = 35 * time.Second
	voiceControlTimeout = 5 * time.Second
	frameDuration       = 20 * time.Millisecond
	maxTrackFrames      = int(2 * time.Hour / frameDuration)
)

var (
	errWrongVoiceChannel = errors.New("you need to be in the bot's voice channel")
	errVoiceUnavailable  = errors.New("bot is not currently in a voice channel")
	errNoPlayback        = errors.New("no song is currently playing")
	errQueueFull         = fmt.Errorf("queue is full (max %d songs)", MaxQueueSize)
)

type SongRequest struct {
	FilePath         string
	SongName         string
	RequestedBy      snowflake.ID
	ChannelID        snowflake.ID
	MessageChannelID snowflake.ID
}

type playback struct {
	song   SongRequest
	ctx    context.Context
	cancel context.CancelFunc
}

func newPlayback(song SongRequest) *playback {
	ctx, cancel := context.WithCancel(context.Background())
	return &playback{song: song, ctx: ctx, cancel: cancel}
}

type guildVoiceState struct {
	mu        sync.Mutex
	conn      voice.Conn
	current   *playback
	queue     []SongRequest
	idleTimer *time.Timer
	retired   bool
}

type VoiceManager struct {
	mu                  sync.Mutex
	guilds              map[snowflake.ID]*guildVoiceState
	autoDisconnectDelay time.Duration
}

func NewVoiceManager(autoDisconnectDelay time.Duration) *VoiceManager {
	return &VoiceManager{
		guilds:              make(map[snowflake.ID]*guildVoiceState),
		autoDisconnectDelay: autoDisconnectDelay,
	}
}

// lockGuild returns a locked, live state. Never wait for a guild while holding
// the map lock: joins and disconnects must not block unrelated guilds.
func (vm *VoiceManager) lockGuild(guildID snowflake.ID, create bool) *guildVoiceState {
	for {
		vm.mu.Lock()
		state := vm.guilds[guildID]
		if state == nil && create {
			state = &guildVoiceState{}
			vm.guilds[guildID] = state
		}
		vm.mu.Unlock()
		if state == nil {
			return nil
		}
		state.mu.Lock()
		if !state.retired {
			return state
		}
		state.mu.Unlock()
	}
}

func (state *guildVoiceState) stopIdleTimer() {
	if state.idleTimer != nil {
		state.idleTimer.Stop()
		state.idleTimer = nil
	}
}

func (vm *VoiceManager) retire(guildID snowflake.ID, state *guildVoiceState) {
	state.stopIdleTimer()
	if state.conn != nil {
		ctx, cancel := context.WithTimeout(context.Background(), voiceControlTimeout)
		defer cancel()
		state.conn.Close(ctx)
	}
	state.retired = true
	vm.mu.Lock()
	delete(vm.guilds, guildID)
	vm.mu.Unlock()
}

func (vm *VoiceManager) startIdleTimer(client *bot.Client, guildID snowflake.ID, state *guildVoiceState, messageChannelID snowflake.ID) {
	state.stopIdleTimer()
	var timer *time.Timer
	timer = time.AfterFunc(vm.autoDisconnectDelay, func() {
		state.mu.Lock()
		if state.retired || state.current != nil || state.idleTimer != timer {
			state.mu.Unlock()
			return
		}
		vm.retire(guildID, state)
		state.mu.Unlock()
		if client != nil && messageChannelID != 0 {
			sendMessage(client, messageChannelID, "Disconnected from voice channel.")
		}
	})
	state.idleTimer = timer
}

func (state *guildVoiceState) authorize(channelID snowflake.ID) error {
	if state.conn == nil {
		return errVoiceUnavailable
	}
	connected := state.conn.ChannelID()
	if connected == nil {
		return errVoiceUnavailable
	}
	if *connected != channelID {
		return errWrongVoiceChannel
	}
	return nil
}

func (state *guildVoiceState) canSubmit(channelID snowflake.ID) error {
	if state.current != nil && state.current.song.ChannelID != channelID {
		return errWrongVoiceChannel
	}
	if state.conn != nil {
		if err := state.authorize(channelID); err != nil && (err != errVoiceUnavailable || state.current != nil) {
			return err
		}
	}
	if len(state.queue) >= MaxQueueSize {
		return errQueueFull
	}
	return nil
}

func (vm *VoiceManager) CanSubmit(guildID, channelID snowflake.ID) error {
	state := vm.lockGuild(guildID, false)
	if state == nil {
		return nil
	}
	defer state.mu.Unlock()
	return state.canSubmit(channelID)
}

func (vm *VoiceManager) SubmitSong(client *bot.Client, guildID snowflake.ID, song SongRequest) (int, bool, error) {
	state := vm.lockGuild(guildID, true)
	defer state.mu.Unlock()
	if memberVoiceChannel(client, guildID, song.RequestedBy) != song.ChannelID {
		if state.conn == nil {
			vm.retire(guildID, state)
		}
		return 0, false, errWrongVoiceChannel
	}
	if err := state.canSubmit(song.ChannelID); err != nil {
		return 0, false, err
	}
	if state.current != nil {
		state.queue = append(state.queue, song)
		return len(state.queue), false, nil
	}

	state.stopIdleTimer()
	if state.conn == nil || state.conn.ChannelID() == nil {
		state.conn = client.VoiceManager.CreateConn(guildID)
		ctx, cancel := context.WithTimeout(context.Background(), voiceJoinTimeout)
		defer cancel()
		if err := state.conn.Open(ctx, song.ChannelID, false, true); err != nil {
			vm.retire(guildID, state)
			return 0, false, fmt.Errorf("failed to join voice channel: %w", err)
		}
	}
	if err := state.authorize(song.ChannelID); err != nil {
		vm.startIdleTimer(client, guildID, state, 0)
		return 0, false, err
	}
	if memberVoiceChannel(client, guildID, song.RequestedBy) != song.ChannelID {
		vm.startIdleTimer(client, guildID, state, 0)
		return 0, false, errWrongVoiceChannel
	}

	state.current = newPlayback(song)
	go vm.playQueue(client, guildID, state, state.conn, state.current)
	return 0, true, nil
}

func (vm *VoiceManager) playQueue(client *bot.Client, guildID snowflake.ID, state *guildVoiceState, conn voice.Conn, current *playback) {
	for {
		if err := streamTrack(current.ctx, conn, current.song); err != nil && current.ctx.Err() == nil {
			log.Printf("error playing %q: %v", current.song.SongName, err)
			if current.song.MessageChannelID != 0 {
				sendMessage(client, current.song.MessageChannelID, fmt.Sprintf("Could not play **%s**.", current.song.SongName))
			}
		}
		current.cancel()

		state.mu.Lock()
		state.current = nil
		if len(state.queue) == 0 || state.authorize(state.queue[0].ChannelID) != nil {
			state.queue = nil
			messageChannelID := current.song.MessageChannelID
			vm.startIdleTimer(client, guildID, state, messageChannelID)
			state.mu.Unlock()
			if messageChannelID != 0 {
				sendMessage(client, messageChannelID, fmt.Sprintf("No more songs in queue. Will disconnect in %s if no new songs are added.", vm.autoDisconnectDelay))
			}
			return
		}

		current = newPlayback(state.queue[0])
		state.queue[0] = SongRequest{}
		state.queue = state.queue[1:]
		state.current = current
		state.mu.Unlock()
		if current.song.MessageChannelID != 0 {
			sendMessage(client, current.song.MessageChannelID, fmt.Sprintf("Now playing: **%s**", current.song.SongName))
		}
	}
}

func streamTrack(ctx context.Context, conn voice.Conn, song SongRequest) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	file, err := openTrack(song.FilePath)
	if err != nil {
		return err
	}
	defer file.Close()

	speakingCtx, cancel := context.WithTimeout(ctx, voiceControlTimeout)
	err = conn.SetSpeaking(speakingCtx, voice.SpeakingFlagMicrophone)
	cancel()
	if err != nil {
		return err
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), voiceControlTimeout)
		defer cancel()
		if err := conn.SetSpeaking(ctx, voice.SpeakingFlagNone); err != nil {
			log.Printf("error clearing speaking state: %v", err)
		}
	}()

	warmup := time.NewTimer(250 * time.Millisecond)
	defer warmup.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-warmup.C:
	}

	ticker := time.NewTicker(frameDuration)
	defer ticker.Stop()
	reader := bufio.NewReader(file)
	var frame [maxOpusFrameBytes]byte
	var size int
	for frameCount := 0; ctx.Err() == nil; frameCount++ {
		n, err := readOpusFrame(reader, frame[:])
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		size += 2 + n
		if frameCount >= maxTrackFrames || size > maxTrackBytes {
			return errors.New("track exceeds playback limits")
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
		if channelID := conn.ChannelID(); channelID == nil || *channelID != song.ChannelID {
			return errWrongVoiceChannel
		}
		if _, err := conn.UDP().Write(frame[:n]); err != nil {
			return fmt.Errorf("send audio frame: %w", err)
		}
	}
	return ctx.Err()
}

func (vm *VoiceManager) StopPlayback(client *bot.Client, guildID, userID snowflake.ID) (int, error) {
	state := vm.lockGuild(guildID, false)
	if state == nil {
		return 0, errVoiceUnavailable
	}
	defer state.mu.Unlock()
	if err := state.authorize(memberVoiceChannel(client, guildID, userID)); err != nil {
		return 0, err
	}

	count := len(state.queue)
	state.queue = nil
	if state.current == nil {
		vm.startIdleTimer(client, guildID, state, 0)
	} else {
		state.current.cancel()
	}
	return count, nil
}

func (vm *VoiceManager) SkipSong(client *bot.Client, guildID, userID snowflake.ID) error {
	state := vm.lockGuild(guildID, false)
	if state == nil {
		return errNoPlayback
	}
	defer state.mu.Unlock()
	if err := state.authorize(memberVoiceChannel(client, guildID, userID)); err != nil {
		return err
	}
	if state.current == nil {
		return errNoPlayback
	}
	state.current.cancel()
	return nil
}

func (vm *VoiceManager) QueueSnapshot(client *bot.Client, guildID, userID snowflake.ID) (current *SongRequest, queue []SongRequest, err error) {
	state := vm.lockGuild(guildID, false)
	if state == nil {
		return nil, nil, nil
	}
	defer state.mu.Unlock()
	channelID := memberVoiceChannel(client, guildID, userID)
	if err := state.authorize(channelID); err != nil {
		if err == errVoiceUnavailable {
			return nil, nil, nil
		}
		return nil, nil, err
	}
	if state.current != nil && state.current.song.ChannelID == channelID {
		song := state.current.song
		return &song, slices.Clone(state.queue), nil
	}
	return nil, nil, nil
}
