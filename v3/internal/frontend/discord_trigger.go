package frontend

import (
	"fmt"
	"strings"

	"github.com/bwmarrin/discordgo"
)

// triggerMode is the Discord response policy (discord.mode in config).
type triggerMode string

const (
	modeMention    triggerMode = "mention"
	modeWakeWord   triggerMode = "wake_word"
	modeEverything triggerMode = "everything"
)

// parseMode normalises the configured mode ("" and unknown → mention).
func parseMode(raw string) triggerMode {
	normalised := strings.ToLower(strings.TrimSpace(raw))
	normalised = strings.ReplaceAll(normalised, "-", "_")
	normalised = strings.ReplaceAll(normalised, " ", "_")
	switch normalised {
	case "everything", "all":
		return modeEverything
	case "wake_word", "wakeword", "wake":
		return modeWakeWord
	default:
		return modeMention
	}
}

// mentionForms are the two ways Discord renders a user mention
// (<@ID> plain, <@!ID> with nickname).
func mentionForms(userID string) []string {
	return []string{"<@" + userID + ">", "<@!" + userID + ">"}
}

// isMentioned reports whether the message mentions the bot.
func isMentioned(content, botID string) bool {
	for _, form := range mentionForms(botID) {
		if strings.Contains(content, form) {
			return true
		}
	}
	return false
}

// stripMentions removes every mention of the bot from the content.
func stripMentions(content, botID string) string {
	for _, form := range mentionForms(botID) {
		content = strings.ReplaceAll(content, form, "")
	}
	return strings.TrimSpace(content)
}

// shouldRespond is the mention/wake-word/reply decision for guild
// messages. DMs always respond (handled by the caller).
func shouldRespond(mode triggerMode, content, wakeWord, botID string, replyToBot bool) bool {
	if mode == modeEverything {
		return true
	}
	if replyToBot {
		// Replying to one of the bot's messages is addressing the bot,
		// mention or not.
		return true
	}
	if isMentioned(content, botID) {
		return true
	}
	if mode == modeWakeWord && wakeWord != "" &&
		strings.HasPrefix(strings.ToLower(strings.TrimSpace(content)), strings.ToLower(wakeWord)) {
		return true
	}
	return false
}

// cleanTriggerText strips mentions and the wake word, returning the text
// the agent should see ("" when nothing is left).
func cleanTriggerText(content, wakeWord, botID string) string {
	content = stripMentions(content, botID)
	if wakeWord != "" {
		lower := strings.ToLower(content)
		word := strings.ToLower(wakeWord)
		if strings.HasPrefix(lower, word) {
			content = strings.TrimSpace(content[len(wakeWord):])
		}
	}
	return strings.TrimSpace(content)
}

// replyContext builds the "[replying to …]" note appended to the user's
// text so the agent knows what was being answered. referenced may be nil
// (deleted or unfetchable): the note then says so. fetch is only called
// when the snapshot is missing.
func replyContext(referenced *discordgo.Message, ref *discordgo.MessageReference,
	botID string, fetch func(channelID, messageID string) (*discordgo.Message, error)) string {

	if ref == nil || ref.MessageID == "" {
		return ""
	}
	if referenced == nil && fetch != nil {
		if m, err := fetch(ref.ChannelID, ref.MessageID); err == nil {
			referenced = m
		}
	}
	const maxLen = 400
	quoted := ""
	if referenced != nil && strings.TrimSpace(referenced.Content) != "" {
		quoted = strings.TrimSpace(referenced.Content)
		if len(quoted) > maxLen {
			quoted = quoted[:maxLen-1] + "…"
		}
		quoted = " \"" + strings.ReplaceAll(quoted, "\"", "'") + "\""
	}
	if referenced != nil && referenced.Author != nil && referenced.Author.ID == botID {
		return fmt.Sprintf("[replying to your earlier message:%s]", quoted)
	}
	author := "someone"
	if referenced != nil && referenced.Author != nil {
		author = referenced.Author.DisplayName()
	}
	if quoted == "" {
		return fmt.Sprintf("[replying to %s's message (its content could not be loaded)]", author)
	}
	return fmt.Sprintf("[replying to %s's message:%s]", author, quoted)
}
