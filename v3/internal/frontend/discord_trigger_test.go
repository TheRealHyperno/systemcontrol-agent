package frontend

import (
	"testing"

	"github.com/bwmarrin/discordgo"
)

const (
	testBotID   = "999000111222333444"
	testUserID  = "555666777888999000"
	testOtherID = "111222333444555666"
)

func TestShouldRespond(t *testing.T) {
	cases := []struct {
		name       string
		mode       triggerMode
		content    string
		replyToBot bool
		want       bool
	}{
		// The reported bug: a reply to the bot's message must trigger.
		{"reply to bot, mention mode", modeMention, "what did you mean?", true, true},
		{"reply to bot, wake word mode", modeWakeWord, "what did you mean?", true, true},
		{"reply to other user, mention mode", modeMention, "what did you mean?", false, false},
		{"plain message, mention mode", modeMention, "hello", false, false},
		{"mentioned, mention mode", modeMention, "<@" + testBotID + "> hello", false, true},
		{"nickname mention, mention mode", modeMention, "<@!" + testBotID + "> hello", false, true},
		{"wake word", modeWakeWord, "hey systemc what's up", false, true},
		{"wake word wrong prefix", modeWakeWord, "lol hey systemc", false, false},
		{"everything mode always", modeEverything, "anything at all", false, true},
	}
	for _, tc := range cases {
		if got := shouldRespond(tc.mode, tc.content, "hey systemc", testBotID, tc.replyToBot); got != tc.want {
			t.Errorf("%s: shouldRespond = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestCleanTriggerText(t *testing.T) {
	if got := cleanTriggerText("<@"+testBotID+"> run the backup", "", testBotID); got != "run the backup" {
		t.Errorf("plain mention strip = %q", got)
	}
	if got := cleanTriggerText("<@!"+testBotID+"> run the backup", "", testBotID); got != "run the backup" {
		t.Errorf("nickname mention strip = %q", got)
	}
	if got := cleanTriggerText("Hey SystemC  what's the disk usage", "hey systemc", testBotID); got != "what's the disk usage" {
		t.Errorf("wake word strip = %q", got)
	}
	// Mention + wake word together: mention stripped, wake word gone too.
	if got := cleanTriggerText("<@"+testBotID+"> hey systemc status", "hey systemc", testBotID); got != "status" {
		t.Errorf("both stripped = %q", got)
	}
}

func TestReplyContext(t *testing.T) {
	botMsg := &discordgo.Message{
		Content: "the backup ran fine, 42 files copied",
		Author:  &discordgo.User{ID: testBotID, Username: "SystemC"},
	}
	userMsg := &discordgo.Message{
		Content: "can you also clean the tmp folder",
		Author:  &discordgo.User{ID: testOtherID, Username: "alice"},
	}
	ref := &discordgo.MessageReference{MessageID: "m1", ChannelID: "c1"}

	// Replying to the bot: the agent must be told what it said earlier.
	got := replyContext(botMsg, ref, testBotID, nil)
	want := `[replying to your earlier message: "the backup ran fine, 42 files copied"]`
	if got != want {
		t.Errorf("reply-to-bot context =\n  %q\nwant\n  %q", got, want)
	}

	// Replying to someone else (bot mentioned): quote that person.
	got = replyContext(userMsg, ref, testBotID, nil)
	want = `[replying to alice's message: "can you also clean the tmp folder"]`
	if got != want {
		t.Errorf("reply-to-user context =\n  %q\nwant\n  %q", got, want)
	}

	// Snapshot missing → fetched.
	fetchCalls := 0
	fetch := func(channelID, messageID string) (*discordgo.Message, error) {
		fetchCalls++
		return botMsg, nil
	}
	got = replyContext(nil, ref, testBotID, fetch)
	if fetchCalls != 1 || got != want2() {
		t.Errorf("fetched context = %q (calls=%d)", got, fetchCalls)
	}

	// Snapshot missing and fetch fails → explicit note, never silent.
	fail := func(channelID, messageID string) (*discordgo.Message, error) {
		return nil, errFake{}
	}
	got = replyContext(nil, ref, testBotID, fail)
	if got != "[replying to someone's message (its content could not be loaded)]" {
		t.Errorf("failed-fetch context = %q", got)
	}

	// No reference at all → empty note.
	if got := replyContext(botMsg, nil, testBotID, nil); got != "" {
		t.Errorf("no-reference context = %q", got)
	}

	// Long quoted content is trimmed.
	long := make([]byte, 1000)
	for i := range long {
		long[i] = 'x'
	}
	botMsg.Content = string(long)
	got = replyContext(botMsg, ref, testBotID, nil)
	if len(got) > 460 {
		t.Errorf("long quote not trimmed (%d chars)", len(got))
	}
}

func want2() string {
	return `[replying to your earlier message: "the backup ran fine, 42 files copied"]`
}

type errFake struct{}

func (errFake) Error() string { return "not found" }

func TestParseMode(t *testing.T) {
	if parseMode("") != modeMention {
		t.Error("empty → mention")
	}
	if parseMode("EVERYTHING") != modeEverything {
		t.Error("EVERYTHING → everything")
	}
	if parseMode("wake-word") != modeWakeWord {
		t.Error("wake-word → wake_word")
	}
	if parseMode("garbage") != modeMention {
		t.Error("garbage → mention")
	}
}
