package aguistore

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Artui/go-services/aguix"
)

// Thread is one row of a user's thread list.
type Thread struct {
	ID    string
	Title string
	// Preview is the newest text the user or the assistant wrote, on one line.
	Preview   string
	UpdatedAt time.Time

	// The run status a RunStore keeps: RunID and Status are empty when no run
	// has started, Interrupts are a waiting run's as RUN_FINISHED sent them,
	// and LastReadAt is zero until MarkRead.
	RunID      string
	Status     string
	Reason     string
	Interrupts json.RawMessage
	LastReadAt time.Time
}

// Store keeps each user's threads. Every method is scoped to userID: a thread
// another user owns is not found.
type Store interface {
	// LoadThread returns the thread's messages, and false with no error when
	// the user has no such thread.
	LoadThread(ctx context.Context, userID, threadID string) ([]aguix.Message, bool, error)
	// SaveThread replaces the thread's messages and its preview, creating the
	// thread when the user has none by that id. A new thread is titled from its
	// first user message; a saved title is never replaced by a save.
	SaveThread(ctx context.Context, userID, threadID string, messages []aguix.Message) error
	// ListThreads returns at most limit of the user's threads, the most
	// recently saved first.
	ListThreads(ctx context.Context, userID string, limit int) ([]Thread, error)
	// RenameThread sets the thread's title, less what a text column
	// refuses. A thread the user does not have is an error wrapping services.ErrNotFound.
	RenameThread(ctx context.Context, userID, threadID, title string) error
	// DeleteThread removes the thread; one the user does not have is no error.
	DeleteThread(ctx context.Context, userID, threadID string) error
}

// Option configures a store.
type Option func(*config)

type config struct {
	now       func() time.Time
	dialect   Dialect
	memory    *ADKMemory
	memoryApp string
}

// WithClock sets the clock a store stamps each save with; the default is
// time.Now.
func WithClock(now func() time.Time) Option {
	return func(c *config) { c.now = now }
}

func configure(opts []Option) config {
	c := config{now: time.Now}
	for _, opt := range opts {
		opt(&c)
	}
	return c
}

const (
	titleLimit   = 60
	previewLimit = 120
	defaultTitle = "New conversation"
)

// titleFrom is the first user message with text, as django-spec-agents titles
// a thread: a message that is only a /command is put in words.
func titleFrom(messages []aguix.Message) string {
	for _, m := range messages {
		if m.Role == "user" {
			if text := clean(m); text != "" {
				if command := loneCommand.FindStringSubmatch(text); command != nil {
					text = inWords(command[1])
				}
				return truncate(text, titleLimit)
			}
		}
	}
	return defaultTitle
}

// previewFrom is the newest text of the user or the assistant; a tool's answer
// and the like are not what was said.
func previewFrom(messages []aguix.Message) string {
	for i := len(messages) - 1; i >= 0; i-- {
		if role := messages[i].Role; role != "user" && role != "assistant" {
			continue
		}
		if text := clean(messages[i]); text != "" {
			return truncate(text, previewLimit)
		}
	}
	return ""
}

var (
	// loneCommand is SKILL_TOKEN in agents-web-components, as a whole message.
	loneCommand    = regexp.MustCompile(`^/([A-Za-z0-9][A-Za-z0-9_.-]*)$`)
	nameSeparators = regexp.MustCompile(`[._-]+`)
	wordBoundary   = regexp.MustCompile(`([a-z0-9])([A-Z])`)
)

// inWords is prettifyToolName in agents-web-components, over the ASCII a
// command is made of: "listInvoices.retrieve" is "List invoices retrieve".
func inWords(name string) string {
	spaced := nameSeparators.ReplaceAllString(name, " ")
	// A capital that starts an ordinary word is lowered; one in an acronym stays.
	var words strings.Builder
	for i := 0; i < len(spaced); i++ {
		afterWord := i >= 1 && i+1 < len(spaced) &&
			(isLower(spaced[i-1]) || isDigit(spaced[i-1])) && isLower(spaced[i+1])
		afterAcronym := i >= 2 && i+2 < len(spaced) &&
			isUpper(spaced[i-2]) && isUpper(spaced[i-1]) && isLower(spaced[i+1]) && isLower(spaced[i+2])
		if isUpper(spaced[i]) && (afterWord || afterAcronym) {
			words.WriteByte(' ')
			words.WriteByte(spaced[i] - 'A' + 'a')
			continue
		}
		words.WriteByte(spaced[i])
	}
	out := strings.TrimSpace(wordBoundary.ReplaceAllString(words.String(), "$1 $2"))
	return strings.ToUpper(out[:1]) + out[1:]
}

func isLower(b byte) bool { return 'a' <= b && b <= 'z' }

func isUpper(b byte) bool { return 'A' <= b && b <= 'Z' }

func isDigit(b byte) bool { return '0' <= b && b <= '9' }

// clean is a message's string content on one line; content in parts or an
// object has none, as the client reads it.
func clean(m aguix.Message) string {
	if len(m.Content) == 0 || m.Content[0] != '"' {
		return ""
	}
	return oneLine(m.Text())
}

// oneLine collapses text's whitespace and drops any NUL.
func oneLine(text string) string {
	return strings.Join(strings.Fields(columnText(text)), " ")
}

// columnText is text as every dialect's text column keeps it: no NUL, which
// Postgres refuses, and valid UTF-8, which Postgres and MySQL ask for.
func columnText(text string) string {
	return strings.ToValidUTF8(strings.ReplaceAll(text, "\x00", ""), "\uFFFD")
}

// errNotText is what a store answers for an id a text column refuses.
var errNotText = errors.New("aguistore: an id must be text without a NUL")

// unstorable reports an id a text column refuses (a NUL, invalid UTF-8): no
// store holds it, and it is never cleaned, as two ids would become one.
func unstorable(id string) bool {
	return strings.ContainsRune(id, 0) || !utf8.ValidString(id)
}

func truncate(text string, limit int) string {
	if utf8.RuneCountInString(text) <= limit {
		return text
	}
	return strings.TrimRight(string([]rune(text)[:limit-1]), " ") + "…"
}
