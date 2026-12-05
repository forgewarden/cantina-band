package discord

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/disgoorg/disgo/bot"
	discordapi "github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

// handleCommands routes all commands to appropriate handlers
func handleCommands(s *bot.Client, m *events.MessageCreate) {
	if m.GuildID == nil {
		return
	}

	// Ignore bot's own messages
	if m.Message.Author.ID == s.ID() {
		return
	}

	// Route to appropriate handler based on prefix
	switch {
	case strings.HasPrefix(m.Message.Content, "!play"):
		songRequestHandler(s, m)
	case strings.HasPrefix(m.Message.Content, "!stop"):
		stopRequestHandler(s, m)
	case strings.HasPrefix(m.Message.Content, "!skip"):
		skipRequestHandler(s, m)
	case strings.HasPrefix(m.Message.Content, "!queue"):
		queueRequestHandler(s, m)
	case strings.HasPrefix(m.Message.Content, "!nowplaying"):
		nowPlayingHandler(s, m)
	}
}

func songRequestHandler(s *bot.Client, m *events.MessageCreate) {
	prefix := "!play"
	songRequest := strings.TrimSpace(m.Message.Content[len(prefix):])

	if songRequest == "" {
		sendMessage(s, m.ChannelID, "No song was requested! Usage: !play <song name>")
		return
	}

	log.Println("user requested song:", songRequest)

	guildID := *m.GuildID
	channelID := memberVoiceChannel(s, guildID, m.Message.Author.ID)
	if channelID == 0 {
		sendMessage(s, m.ChannelID, "You need to be in a voice channel to play music!")
		return
	}
	if err := voiceManager.CanSubmit(guildID, channelID); err != nil {
		sendMessage(s, m.ChannelID, err.Error())
		return
	}

	release, ok := trackResolver.reserve(guildID)
	if !ok {
		sendMessage(s, m.ChannelID, "Too many song requests are pending. Try again shortly.")
		return
	}
	defer release()

	songPath, songName, err := trackResolver.resolve(songRequest, func() {
		sendMessage(s, m.ChannelID, fmt.Sprintf("**%s** is not in the local library. Downloading it now...", songRequest))
	})
	if err != nil {
		log.Println("error resolving song:", err)
		sendMessage(s, m.ChannelID, fmt.Sprintf("Could not find song: %s", songRequest))
		return
	}

	// Create song request
	song := SongRequest{
		FilePath:         songPath,
		SongName:         songName,
		RequestedBy:      m.Message.Author.ID,
		ChannelID:        channelID,
		MessageChannelID: m.ChannelID,
	}

	position, started, err := voiceManager.SubmitSong(s, guildID, song)
	if err != nil {
		sendMessage(s, m.ChannelID, fmt.Sprintf("Error playing song: %v", err))
		return
	}
	if !started {
		sendMessage(s, m.ChannelID,
			fmt.Sprintf("Added **%s** to the queue (Position: %d)", songName, position))
	} else {
		sendMessage(s, m.ChannelID, fmt.Sprintf("Now playing: **%s**", songName))
	}
}

func stopRequestHandler(s *bot.Client, m *events.MessageCreate) {
	queueCount, err := voiceManager.StopPlayback(s, *m.GuildID, m.Message.Author.ID)
	if err != nil {
		sendMessage(s, m.ChannelID, err.Error())
		return
	}
	if queueCount > 0 {
		sendMessage(s, m.ChannelID,
			fmt.Sprintf("Stopping music and clearing %d queued song(s)...", queueCount))
	} else {
		sendMessage(s, m.ChannelID, "Stopping music...")
	}
}

func skipRequestHandler(s *bot.Client, m *events.MessageCreate) {
	if err := voiceManager.SkipSong(s, *m.GuildID, m.Message.Author.ID); err != nil {
		sendMessage(s, m.ChannelID, err.Error())
		return
	}
	sendMessage(s, m.ChannelID, "Skipping current song.")
}

func queueRequestHandler(s *bot.Client, m *events.MessageCreate) {
	guildID := *m.GuildID
	current, queue, err := voiceManager.QueueSnapshot(s, guildID, m.Message.Author.ID)
	if err != nil {
		sendMessage(s, m.ChannelID, err.Error())
		return
	}

	if len(queue) == 0 {
		// Check if currently playing
		if current != nil {
			sendMessage(s, m.ChannelID,
				fmt.Sprintf("Currently playing: **%s**\nQueue is empty.", current.SongName))
		} else {
			sendMessage(s, m.ChannelID, "Queue is empty and no song is playing.")
		}
		return
	}

	// Build queue message
	var message strings.Builder

	// Show current song if playing
	if current != nil {
		message.WriteString(fmt.Sprintf("**Now Playing:** %s\n\n", current.SongName))
	}

	message.WriteString("**Queue:**\n")
	for i, song := range queue {
		message.WriteString(fmt.Sprintf("%d. %s\n", i+1, song.SongName))
		if i >= 9 { // Limit display to 10 items
			break
		}
	}

	sendMessage(s, m.ChannelID, message.String())
}

func nowPlayingHandler(s *bot.Client, m *events.MessageCreate) {
	guildID := *m.GuildID
	current, queue, err := voiceManager.QueueSnapshot(s, guildID, m.Message.Author.ID)
	if err != nil {
		sendMessage(s, m.ChannelID, err.Error())
		return
	}
	if current == nil {
		sendMessage(s, m.ChannelID, "No song is currently playing.")
		return
	}

	queueCount := len(queue)
	if queueCount > 0 {
		sendMessage(s, m.ChannelID,
			fmt.Sprintf("**Now Playing:** %s\n(%d song(s) in queue)",
				current.SongName, queueCount))
	} else {
		sendMessage(s, m.ChannelID,
			fmt.Sprintf("**Now Playing:** %s", current.SongName))
	}
}

func memberVoiceChannel(client *bot.Client, guildID, userID snowflake.ID) snowflake.ID {
	state, ok := client.Caches.VoiceState(guildID, userID)
	if !ok || state.ChannelID == nil {
		return 0
	}
	return *state.ChannelID
}

func sendMessage(client *bot.Client, channelID snowflake.ID, content string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	message := discordapi.NewMessageCreate().WithContent(content).WithAllowedMentions(&discordapi.AllowedMentions{
		Parse: []discordapi.AllowedMentionType{},
		Roles: []snowflake.ID{},
		Users: []snowflake.ID{},
	})
	if _, err := client.Rest.CreateMessage(channelID, message, rest.WithCtx(ctx)); err != nil {
		log.Printf("error sending Discord message: %v", err)
	}
}
