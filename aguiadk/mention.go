package aguiadk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	services "github.com/Artui/go-services"
	"github.com/Artui/go-services/aguix"
)

const (
	// maxRunMentions is how many mentions one run resolves, the newest
	// messages' first; the rest are not told.
	maxRunMentions = 20
	// maxMentionMatches is how many matches one search answers.
	maxMentionMatches = 50
	// maxMentionQueryChars is the longest query a source is asked.
	maxMentionQueryChars = 200
	// maxMentionTextChars is how much of one mention's resolved text the model
	// is told, and maxMentionClientChars of what the browser wrote.
	maxMentionTextChars   = 500
	maxMentionClientChars = 120

	mentionsLabel      = "What the user mentioned in this conversation"
	mentionNotResolved = "not found or not permitted"
)

// MentionSource is what one trigger character finds in the web component's
// composer, and what the agent is told of what the user picked.
//
// Give the same sources to WithMentions, which tells the agent, and to
// MentionCatalog, which serves the menu. Search, Resolve and OnError are called
// from many requests at once.
type MentionSource struct {
	// Name is the word a search names the source by.
	Name string
	// Trigger is the character that opens the menu, such as '@' or '#': not a
	// letter, a digit, white space or '/', which opens the skills.
	Trigger rune
	// Label is what the menu calls the source; the name when blank.
	Label string
	// Kinds are the kinds of thing Search offers and Resolve answers, in the
	// host's own words. A message names only a kind and an id, so no two
	// sources share one.
	Kinds []string
	// Search answers what the user may mention, best first and already limited
	// to what they may see. An empty query asks for suggestions.
	Search func(ctx context.Context, userID, query string) ([]MentionMatch, error)
	// Resolve answers a short text for each ref the user may see, and leaves
	// out the rest, whether missing or not permitted. It is asked once per run,
	// for every ref of the source's kinds. An id is whatever the browser sent,
	// so check access here as if Search had never offered it.
	Resolve func(ctx context.Context, userID string, refs []MentionRef) (map[MentionKey]string, error)
	// OnError, when set, hears each error Search and Resolve return, and each
	// match dropped because its kind is not in Kinds.
	OnError func(error)
}

// MentionMatch is one thing a person may mention, as a search offers it.
type MentionMatch struct {
	// ID names the thing within its Kind, one of the source's Kinds.
	ID   string
	Kind string
	// Label is what the menu shows, and what the message then says after the
	// trigger.
	Label string
	// Description is the menu's second line, if any.
	Description string
}

// MentionKey names one thing across every source.
type MentionKey struct{ Kind, ID string }

// MentionRef is one reference a user message carries: a claim from the browser,
// not a fact. Label and Text are only what the browser wrote, so a Resolve
// never answers with them.
type MentionRef struct {
	MentionKey
	// Label is the match's label as the composer showed it.
	Label string
	// Text is what stands in the message, such as "@Ana Silva".
	Text string
}

// WithMentions tells the agent what the user's messages mention.
//
// The web component puts a reference on the user message for each thing the
// person picked from the menu MentionCatalog serves, in metadata under
// mentions, as {id, kind, label, text}. Every run resolves each reference
// again, as the run's user, so access taken away between two runs takes effect
// in the second. It reads the whole conversation the run continues, the stored
// one for a resume, newest message first and each thing once, and resolves 20
// at most.
//
// What a source answers is data other people wrote, so it goes into
// WithRunContext's fenced block, ahead of the page's own entries, which the
// block's cap therefore cuts first. The block is added for the mentions alone
// when WithRunContext is not given. It is never part of the conversation, so
// the resolved text is neither streamed nor stored with the thread. Each text
// is cut to one line of 500 characters: answer a title and let the agent read
// the rest with a tool.
//
// A reference that does not resolve is told as "not found or not permitted",
// one wording for both, so the agent cannot reveal that a thing exists. A
// source whose Resolve fails has all its references told so too, and the run
// goes on; its OnError hears why.
//
// New refuses a source without a name, a usable trigger, a kind, a Search or a
// Resolve, and two sources that share a name, a trigger or a kind. With no
// sources the references are ignored.
func WithMentions(sources ...MentionSource) Option {
	return func(b *bridge) {
		checked, err := checkMentions(sources)
		if err != nil {
			b.optErr = err
			return
		}
		b.instructions.mentions = checked
	}
}

// checkMentions copies sources, or refuses the first that breaks a rule.
func checkMentions(sources []MentionSource) ([]MentionSource, error) {
	names, triggers, kinds := map[string]bool{}, map[rune]bool{}, map[string]bool{}
	checked := slices.Clone(sources)
	for i := range checked {
		s := &checked[i]
		s.Kinds = slices.Clone(s.Kinds)
		switch {
		case strings.TrimSpace(s.Name) == "":
			return nil, errors.New("aguiadk: every mention source needs a name")
		case !opensMentions(s.Trigger):
			return nil, fmt.Errorf("aguiadk: mention source %q cannot have the trigger %q: "+
				"it is one character, and not a letter, a digit, white space or '/'", s.Name, s.Trigger)
		case len(s.Kinds) == 0:
			return nil, fmt.Errorf("aguiadk: mention source %q names no kind", s.Name)
		case s.Search == nil || s.Resolve == nil:
			return nil, fmt.Errorf("aguiadk: mention source %q needs a Search and a Resolve", s.Name)
		case names[s.Name]:
			return nil, fmt.Errorf("aguiadk: two mention sources share the name %q", s.Name)
		case triggers[s.Trigger]:
			return nil, fmt.Errorf("aguiadk: two mention sources share the trigger %q", s.Trigger)
		}
		names[s.Name], triggers[s.Trigger] = true, true
		slices.Sort(s.Kinds)
		s.Kinds = slices.Compact(s.Kinds)
		for _, kind := range s.Kinds {
			if strings.TrimSpace(kind) == "" {
				return nil, fmt.Errorf("aguiadk: mention source %q has a blank kind", s.Name)
			}
			if kinds[kind] {
				return nil, fmt.Errorf("aguiadk: two mention sources share the kind %q", kind)
			}
			kinds[kind] = true
		}
		if strings.TrimSpace(s.Label) == "" {
			s.Label = s.Name
		}
	}
	return checked, nil
}

// opensMentions reports whether r may be a trigger. A byte order mark is white
// space to a browser and not to Go.
func opensMentions(r rune) bool {
	return utf8.ValidRune(r) && r != '/' && r != '\ufeff' &&
		!unicode.IsLetter(r) && !unicode.IsNumber(r) && !unicode.IsSpace(r) && !unicode.IsControl(r)
}

func (s *MentionSource) report(err error) {
	if s.OnError != nil {
		s.OnError(fmt.Errorf("aguiadk: mention source %q: %w", s.Name, err))
	}
}

// mentioned are the references the user's messages carry, newest message first
// and each thing once, up to maxRunMentions.
func mentioned(messages []aguix.Message) []MentionRef {
	var found []MentionRef
	seen := map[MentionKey]bool{}
	for _, m := range slices.Backward(messages) {
		if m.Role != "user" {
			continue
		}
		for _, ref := range mentionRefs(m) {
			if seen[ref.MentionKey] {
				continue
			}
			seen[ref.MentionKey] = true
			if found = append(found, ref); len(found) == maxRunMentions {
				return found
			}
		}
	}
	return found
}

// mentionRefs are the references in a message's metadata that carry every field
// the contract requires.
func mentionRefs(m aguix.Message) []MentionRef {
	var meta struct {
		Mentions []json.RawMessage `json:"mentions"`
	}
	if json.Unmarshal(m.Metadata, &meta) != nil {
		return nil
	}
	var out []MentionRef
	for _, raw := range meta.Mentions {
		var ref struct {
			ID    string  `json:"id"`
			Kind  string  `json:"kind"`
			Label *string `json:"label"`
			Text  string  `json:"text"`
		}
		if json.Unmarshal(raw, &ref) != nil || ref.Label == nil ||
			strings.TrimSpace(ref.ID) == "" || strings.TrimSpace(ref.Kind) == "" || strings.TrimSpace(ref.Text) == "" {
			continue
		}
		out = append(out, MentionRef{
			MentionKey: MentionKey{Kind: ref.Kind, ID: ref.ID}, Label: *ref.Label, Text: ref.Text,
		})
	}
	return out
}

// resolveMentions is what the agent is told of the conversation's mentions, one
// line each, as django-ag-ui tells it. Its value is empty when there are none.
func resolveMentions(
	ctx context.Context, sources []MentionSource, userID string, messages []aguix.Message,
) aguix.ContextItem {
	item := aguix.ContextItem{Description: mentionsLabel}
	if len(sources) == 0 {
		return item
	}
	refs := mentioned(messages)
	texts := map[MentionKey]string{}
	for i := range sources {
		s := &sources[i]
		var own []MentionRef
		for _, ref := range refs {
			if slices.Contains(s.Kinds, ref.Kind) {
				own = append(own, ref)
			}
		}
		if len(own) == 0 {
			continue
		}
		// A source may keep or reorder the slice it is handed.
		answers, err := s.Resolve(ctx, userID, slices.Clone(own))
		if err != nil {
			s.report(fmt.Errorf("resolving: %w", err))
			continue
		}
		for _, ref := range own {
			texts[ref.MentionKey] = answers[ref.MentionKey]
		}
	}
	lines := make([]string, 0, len(refs))
	for _, ref := range refs {
		said := oneLine(ref.Text, maxMentionClientChars)
		told := oneLine(texts[ref.MentionKey], maxMentionTextChars)
		if told == "" {
			// The refusal leads, so a cut line never shows the browser's words alone.
			lines = append(lines, fmt.Sprintf("- %s: %s", mentionNotResolved, said))
			continue
		}
		lines = append(lines, fmt.Sprintf("- %s (kind: %s, id: %s): %s",
			said, ref.Kind, oneLine(ref.ID, maxMentionClientChars), told))
	}
	item.Value = strings.Join(lines, "\n")
	return item
}

// oneLine is text with its white space collapsed, cut to limit characters.
func oneLine(text string, limit int) string {
	line := []rune(strings.Join(strings.Fields(text), " "))
	if len(line) <= limit {
		return string(line)
	}
	return string(line[:limit-3]) + "..."
}

type triggerEntry struct {
	Name    string `json:"name"`
	Trigger string `json:"trigger"`
	Label   string `json:"label"`
}

type matchEntry struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"`
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

// MentionCatalog serves sources to the web component's data-mentions-url, the
// menu a trigger character opens in the composer.
//
// GET answers the triggers, [{name, trigger, label}]. GET with ?trigger=<name>
// and &q=<text> answers what that source's Search found for the caller, [{id,
// kind, label, description?}], or 404 for a name no source has. At most 50
// matches are sent, and a q over 200 characters matches nothing and is not
// searched. A Search that fails answers 500, or 403 when its error wraps
// services.ErrPermission, and OnError hears it.
//
// Pass the userID WithUserID is given, so a person is offered what their run
// resolves. A caller it refuses is answered 401, or 403 when its error wraps
// services.ErrPermission. A person typing sends many searches, so a host that
// limits its requests counts these too. Serving the menu promises that the run
// reads the references: give the agent WithMentions and the same sources. It
// refuses a nil userID and the sources WithMentions refuses.
func MentionCatalog(
	userID func(context.Context) (string, error), sources ...MentionSource,
) (http.Handler, error) {
	if userID == nil {
		return nil, errors.New("aguiadk: MentionCatalog needs a userID; pass aguiadk.Anonymous for an unauthenticated mount")
	}
	checked, err := checkMentions(sources)
	if err != nil {
		return nil, err
	}
	triggers := make([]triggerEntry, 0, len(checked))
	for _, s := range checked {
		triggers = append(triggers, triggerEntry{Name: s.Name, Trigger: string(s.Trigger), Label: s.Label})
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, err := userID(r.Context())
		if err != nil || user == "" {
			mentionError(w, refusal(err, http.StatusUnauthorized))
			return
		}
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			mentionError(w, http.StatusMethodNotAllowed)
			return
		}
		query := r.URL.Query()
		if !query.Has("trigger") {
			mentionJSON(w, http.StatusOK, triggers)
			return
		}
		at := slices.IndexFunc(checked, func(s MentionSource) bool { return s.Name == query.Get("trigger") })
		if at < 0 {
			mentionJSON(w, http.StatusNotFound, map[string]string{"error": "no such trigger"})
			return
		}
		matches, err := checked[at].matches(r.Context(), user, strings.ToValidUTF8(query.Get("q"), "\ufffd"))
		if err != nil {
			mentionError(w, refusal(err, http.StatusInternalServerError))
			return
		}
		mentionJSON(w, http.StatusOK, matches)
	}), nil
}

// matches are the rows a search answers. A match of a kind the source does not
// declare is dropped, since no run could resolve it.
func (s *MentionSource) matches(ctx context.Context, userID, query string) ([]matchEntry, error) {
	rows := []matchEntry{}
	if utf8.RuneCountInString(query) > maxMentionQueryChars {
		return rows, nil
	}
	found, err := s.Search(ctx, userID, query)
	if err != nil {
		s.report(fmt.Errorf("searching: %w", err))
		return nil, err
	}
	for _, m := range found {
		if len(rows) == maxMentionMatches {
			break
		}
		if !slices.Contains(s.Kinds, m.Kind) {
			s.report(fmt.Errorf("offered the kind %q, which its Kinds do not name", m.Kind))
			continue
		}
		rows = append(rows, matchEntry(m))
	}
	return rows, nil
}

// refusal is the status err is answered with: 403 for a permission error, and
// otherwise the one given.
func refusal(err error, otherwise int) int {
	if errors.Is(err, services.ErrPermission) {
		return http.StatusForbidden
	}
	return otherwise
}

func mentionError(w http.ResponseWriter, status int) {
	mentionJSON(w, status, map[string]string{"error": strings.ToLower(http.StatusText(status))})
}

// mentionJSON answers body, strings only, which always encode.
func mentionJSON(w http.ResponseWriter, status int, body any) {
	encoded, _ := json.Marshal(body)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "private, no-cache")
	w.WriteHeader(status)
	_, _ = w.Write(encoded)
}
