package aguiadk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"unicode"

	"github.com/Artui/go-services/aguix"
	"google.golang.org/adk/v2/tool/skilltoolset/skill"
)

// Skill is a pre-defined action the user picks from the web component's slash
// palette or its chips, by name.
//
// Its Body stays on the server: picking it sends the bare /name, and a run
// whose latest user message opens with it adds the body to its instructions.
type Skill struct {
	// Title labels the skill in the palette and the chips; the name when empty.
	Title string
	// Description is the palette's secondary line, if any.
	Description string
	// Body is what the agent is told to do when the user picks the skill.
	Body string
	// SendImmediately is listed as sendImmediately, which the web component
	// (0.18.0 and later) ignores here: a catalog skill carries no prompt, and
	// the component sends a prompt-less pick as /name at once whatever it says.
	SendImmediately bool
	// Chip also shows the skill as a chip above the composer.
	Chip bool
}

// WithSkills offers skills by name, the token the user types after a slash,
// and the skills of sources, ADK's skilltoolset sources, under their
// frontmatter names.
//
// A run whose latest user message opens with /name, a skill's name, adds
// "# Skill: <name>" and the skill's body to the instructions of every model
// call the run makes, a delegated sub-agent's included, as WithRunContext adds
// its block. A source's skill's body is its SKILL.md instructions, read when
// the run starts; a source that fails to read it, other than not having it,
// fails the run, and a name the skills specification refuses is never asked. The message
// itself is left as the user sent it, so /name stays in the conversation, and
// a name that is no skill's changes nothing. The latest user message decides,
// so a run that answers a browser tool call keeps the skill its user picked.
// A name in skills wins over a source's, and an earlier source over a later.
// Serve the same skills and sources to the web component with SkillCatalog, so
// the palette lists what the agent resolves.
//
// New refuses a name that is empty, starts with a slash or holds white space,
// since the user could not pick it, a skill whose body is blank, since
// picking it would tell the agent nothing, and a nil source.
func WithSkills(skills map[string]Skill, sources ...skill.Source) Option {
	return func(b *bridge) {
		for _, name := range slices.Sorted(maps.Keys(skills)) {
			if err := checkSkill(name, skills[name]); err != nil {
				b.optErr = err
				return
			}
		}
		if slices.Contains(sources, nil) {
			b.optErr = errors.New("aguiadk: WithSkills needs each source to be non-nil")
			return
		}
		b.instructions.skills = skillSet{skills: maps.Clone(skills), sources: slices.Clone(sources)}
	}
}

// skillSet is the skills a run resolves and a catalog lists.
type skillSet struct {
	skills  map[string]Skill
	sources []skill.Source
}

// body is the named skill's body, and false when no skill has the name.
func (ss skillSet) body(ctx context.Context, name string) (string, bool, error) {
	if s, ok := ss.skills[name]; ok {
		return s.Body, true, nil
	}
	// A name no SKILL.md may carry is never looked up, so typed text never
	// reaches a source as a path.
	if !pickable(name) {
		return "", false, nil
	}
	for _, src := range ss.sources {
		text, err := src.LoadInstructions(ctx, name)
		switch {
		case errors.Is(err, skill.ErrSkillNotFound):
			continue
		case err != nil:
			return "", false, fmt.Errorf("aguiadk: loading skill %q: %w", name, err)
		case strings.TrimSpace(text) == "":
			return "", false, nil
		}
		return text, true, nil
	}
	return "", false, nil
}

// pickable reports whether a source's skill may carry name, the skills
// specification's rule, so a run asks a source for it and a catalog lists it.
func pickable(name string) bool {
	return skill.Validate(&skill.Frontmatter{Name: name, Description: name}) == nil
}

func checkSkill(name string, s Skill) error {
	if name == "" || strings.HasPrefix(name, "/") || strings.ContainsFunc(name, unicode.IsSpace) {
		return fmt.Errorf("aguiadk: skill name %q cannot be picked as /name", name)
	}
	if strings.TrimSpace(s.Body) == "" {
		return fmt.Errorf("aguiadk: skill %q has no body", name)
	}
	return nil
}

// skill is the picked skill's instructions, empty when the run picked none.
func (ri runInstructions) skill(ctx context.Context, in aguix.RunInput) (string, error) {
	msg, ok := in.LastUserMessage()
	if !ok {
		return "", nil
	}
	words := strings.Fields(msg.Text())
	if len(words) == 0 || !strings.HasPrefix(words[0], "/") {
		return "", nil
	}
	name := words[0][1:]
	body, ok, err := ri.skills.body(ctx, name)
	if err != nil || !ok {
		return "", err
	}
	return fmt.Sprintf("# Skill: %s\n\n%s", name, body), nil
}

// skillEntry is one row of the catalog, in the camelCase keys the web
// component's data-skills-url reader takes. It never carries a prompt, so the
// component sends /name and the body stays here.
type skillEntry struct {
	Name            string `json:"name"`
	Title           string `json:"title"`
	Description     string `json:"description,omitempty"`
	SendImmediately bool   `json:"sendImmediately,omitempty"`
	Chip            bool   `json:"chip,omitempty"`
}

// SkillCatalog serves skills, and the skills of sources, to the web
// component's data-skills-url, the palette WithSkills resolves.
//
// It answers GET with a JSON array of {name, title, description?,
// sendImmediately?, chip?}, sorted by name, and never a skill's body. A
// source's skill is titled by its name and described by its frontmatter's
// description; the sources are listed on every request, so a skill added to
// one appears without a restart, and a source that fails to list answers 500.
// A source's name the skills specification refuses is not listed, as no run
// asks for it; a skill whose SKILL.md body is blank is listed, though picking
// it adds nothing.
// A name in skills wins over a source's, an earlier source over a later, as
// WithSkills resolves them; a nil source is skipped. A skill still names an
// internal workflow, so mount it behind the same authentication as the
// agent's endpoint.
func SkillCatalog(skills map[string]Skill, sources ...skill.Source) http.Handler {
	set := skillSet{skills: skills}
	for _, src := range sources {
		if src != nil {
			set.sources = append(set.sources, src)
		}
	}
	// Strings and booleans only, which always encode.
	fixed, _ := json.Marshal(set.listed(nil))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		body := fixed
		if len(set.sources) > 0 {
			found, err := set.found(r.Context())
			if err != nil {
				http.Error(w, "internal error", http.StatusInternalServerError)
				return
			}
			body, _ = json.Marshal(set.listed(found))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	})
}

// found is the sources' frontmatters, the first of each name.
func (ss skillSet) found(ctx context.Context) (map[string]*skill.Frontmatter, error) {
	found := map[string]*skill.Frontmatter{}
	for _, src := range ss.sources {
		fms, err := src.ListFrontmatters(ctx)
		if err != nil {
			return nil, err
		}
		for _, fm := range fms {
			if fm == nil || !pickable(fm.Name) {
				continue
			}
			if _, seen := found[fm.Name]; !seen {
				found[fm.Name] = fm
			}
		}
	}
	return found, nil
}

// listed is the catalog's rows: the skills, then the frontmatters no skill
// shadows, sorted by name.
func (ss skillSet) listed(found map[string]*skill.Frontmatter) []skillEntry {
	rows := make([]skillEntry, 0, len(ss.skills)+len(found))
	for name, s := range ss.skills {
		title := s.Title
		if strings.TrimSpace(title) == "" {
			title = name
		}
		rows = append(rows, skillEntry{
			Name: name, Title: title, Description: s.Description,
			SendImmediately: s.SendImmediately, Chip: s.Chip,
		})
	}
	for name, fm := range found {
		if _, shadowed := ss.skills[name]; !shadowed {
			rows = append(rows, skillEntry{Name: name, Title: name, Description: fm.Description})
		}
	}
	slices.SortFunc(rows, func(a, b skillEntry) int { return strings.Compare(a.Name, b.Name) })
	return rows
}
