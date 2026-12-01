package aguiadk

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/Artui/go-services/aguix"
	"google.golang.org/adk/v2/tool/skilltoolset/skill"
)

const reviewBody = "REVIEW-BODY: read the diff twice."

func skillFile(name, description, body string) *fstest.MapFile {
	return &fstest.MapFile{Data: []byte("---\nname: " + name + "\ndescription: " + description + "\n---\n" + body + "\n")}
}

// skillFS is an ADK filesystem source: review is its own, triage is shadowed
// by the map skill of the same name.
func skillFS() fstest.MapFS {
	return fstest.MapFS{
		"review/SKILL.md": skillFile("review", "Review the diff.", reviewBody),
		"triage/SKILL.md": skillFile("triage", "The source's triage.", "SOURCE-TRIAGE"),
		"blank/SKILL.md":  skillFile("blank", "Says nothing.", "   "),
	}
}

// brokenSource fails every read, as a source over an unreachable store would.
type brokenSource struct{ skill.Source }

func (brokenSource) ListFrontmatters(context.Context) ([]*skill.Frontmatter, error) {
	return nil, errors.New("bucket unreachable")
}

func (brokenSource) LoadInstructions(context.Context, string) (string, error) {
	return "", errors.New("bucket unreachable")
}

// askedSource records each name it is asked for and has none of them.
type askedSource struct {
	skill.Source
	asked *[]string
}

func (a askedSource) LoadInstructions(_ context.Context, name string) (string, error) {
	*a.asked = append(*a.asked, name)
	return "", skill.ErrSkillNotFound
}

// nilSource lists a nil frontmatter beside a real one.
type nilSource struct{ skill.Source }

func (nilSource) ListFrontmatters(context.Context) ([]*skill.Frontmatter, error) {
	return []*skill.Frontmatter{nil, {Name: "audit", Description: "Audit the ledger."}, {Name: "Not/Picked", Description: "x"}}, nil
}

func catalogBody(t *testing.T, h http.Handler) (int, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/skills/", nil))
	body, _ := io.ReadAll(rec.Body)
	return rec.Code, string(body)
}

func TestSkillCatalogListsASourcesSkills(t *testing.T) {
	second := skill.NewFileSystemSource(fstest.MapFS{"review/SKILL.md": skillFile("review", "Shadowed.", "x")})
	status, body := catalogBody(t, SkillCatalog(skills, skill.NewFileSystemSource(skillFS()), nil, second, nilSource{}))
	want := `[{"name":"audit","title":"audit","description":"Audit the ledger."},` +
		`{"name":"blank","title":"blank","description":"Says nothing."},` +
		`{"name":"review","title":"review","description":"Review the diff."},` +
		`{"name":"summarize","title":"summarize"},` +
		`{"name":"triage","title":"Triage","description":"Sort the inbox.","sendImmediately":true,"chip":true}]`
	if status != http.StatusOK || body != want {
		t.Errorf("%d\n got %s\nwant %s", status, body, want)
	}
	if strings.Contains(body, "REVIEW-BODY") || strings.Contains(body, "SOURCE-TRIAGE") {
		t.Errorf("a body was listed: %s", body)
	}
}

func TestSkillCatalogReadsItsSourceOnEveryRequest(t *testing.T) {
	files := fstest.MapFS{}
	h := SkillCatalog(nil, skill.NewFileSystemSource(files))
	if _, body := catalogBody(t, h); body != "[]" {
		t.Errorf("empty: %s", body)
	}
	files["review/SKILL.md"] = skillFile("review", "Review the diff.", reviewBody)
	if _, body := catalogBody(t, h); body != `[{"name":"review","title":"review","description":"Review the diff."}]` {
		t.Errorf("added: %s", body)
	}
}

func TestSkillCatalogAnswers500WhenASourceFails(t *testing.T) {
	status, body := catalogBody(t, SkillCatalog(skills, brokenSource{}))
	if status != http.StatusInternalServerError || strings.Contains(body, "bucket") {
		t.Errorf("%d %s", status, body)
	}
}

func sourceRun(t *testing.T, sent string, sources ...skill.Source) (string, served, int) {
	t.Helper()
	llm := &scriptLLM{}
	s := serve(t, mustNew(t, librarian(t, llm), WithSkills(skills, sources...)), input("run-1", text("user", sent)))
	if llm.calls() == 0 {
		return "", s, 0
	}
	return instruction(llm.request(0)), s, llm.calls()
}

func TestAPickedSourceSkillReachesTheModelAsInstructions(t *testing.T) {
	src := skill.NewFileSystemSource(skillFS())
	instr, s, _ := sourceRun(t, "/review the PR", src)
	if len(s.errs) > 0 || !strings.HasSuffix(instr, "\n\n# Skill: review\n\n"+reviewBody) {
		t.Errorf("errors %v, instructions:\n%s", s.errs, instr)
	}
	if strings.Contains(s.body, "REVIEW-BODY") {
		t.Errorf("the skill's body was streamed")
	}
	if instr, _, _ := sourceRun(t, "/triage", src); !strings.HasSuffix(instr, triageBody) {
		t.Errorf("the map's skill does not win:\n%s", instr)
	}
	empty := skill.NewFileSystemSource(fstest.MapFS{})
	if instr, _, _ := sourceRun(t, "/review", empty, src); !strings.HasSuffix(instr, reviewBody) {
		t.Errorf("a later source is not asked:\n%s", instr)
	}
}

func TestAnUnknownBlankOrInvalidSourceSkillAddsNothing(t *testing.T) {
	var asked []string
	for _, sent := range []string{"/nothing", "/blank", "/Not_A_Name", "/../review", "/a--b", "/-x"} {
		instr, s, _ := sourceRun(t, sent, askedSource{asked: &asked}, skill.NewFileSystemSource(skillFS()))
		if len(s.errs) > 0 || strings.Contains(instr, "# Skill:") {
			t.Errorf("%s: errors %v, instructions:\n%s", sent, s.errs, instr)
		}
	}
	if strings.Join(asked, " ") != "nothing blank" {
		t.Errorf("the sources were asked for %q", asked)
	}
}

func TestASourceWhoseSkillIsMisnamedFailsTheRun(t *testing.T) {
	misnamed := skill.NewFileSystemSource(fstest.MapFS{"review/SKILL.md": skillFile("other", "Misfiled.", "x")})
	_, s, calls := sourceRun(t, "/review", misnamed)
	if calls != 0 || len(s.errs) != 1 || !errors.Is(s.errs[0], skill.ErrInvalidSkillName) {
		t.Errorf("%d calls, errors %v", calls, s.errs)
	}
}

func TestASourceThatFailsToReadTheSkillFailsTheRun(t *testing.T) {
	_, s, calls := sourceRun(t, "/review", brokenSource{})
	if calls != 0 || len(s.errs) != 1 || s.errs[0].Error() != `aguiadk: loading skill "review": bucket unreachable` {
		t.Errorf("%d calls, errors %v", calls, s.errs)
	}
	if _, s, calls := sourceRun(t, "plain text", brokenSource{}); calls != 1 || len(s.errs) > 0 {
		t.Errorf("a run that picks no skill read the source: %d %v", calls, s.errs)
	}
}

func TestWithSkillsRefusesANilSource(t *testing.T) {
	_, err := New(librarian(t, &scriptLLM{}), WithUserID(Anonymous), WithSkills(nil, skill.NewFileSystemSource(skillFS()), nil))
	if err == nil || err.Error() != "aguiadk: WithSkills needs each source to be non-nil" {
		t.Errorf("%v", err)
	}
}

func TestAPickedSourceSkillHoldsAcrossTheRunsMessages(t *testing.T) {
	llm := &scriptLLM{}
	in := input("run-1", text("user", "/review"), aguix.Message{ID: "a", Role: "assistant", Content: aguix.TextContent("ok")},
		text("user", "and again"))
	s := serve(t, mustNew(t, librarian(t, llm), WithSkills(nil, skill.NewFileSystemSource(skillFS()))), in)
	if len(s.errs) > 0 || strings.Contains(instruction(llm.request(0)), "# Skill:") {
		t.Errorf("an earlier pick applied to a later turn: %v", s.errs)
	}
}
