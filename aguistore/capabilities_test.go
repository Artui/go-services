package aguistore

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	services "github.com/Artui/go-services"
)

func capabilitiesOf(t *testing.T, doc CapabilitiesDocument) *httptest.ResponseRecorder {
	t.Helper()
	h, err := CapabilitiesHandler(doc, userFromContext)
	if err != nil {
		t.Fatal(err)
	}
	return dirGet(t, h, "/capabilities/", "alice")
}

func TestTheCapabilitiesDocumentNamesEverySurface(t *testing.T) {
	doc := CapabilitiesDocument{
		Capabilities: Capabilities{Transport: &TransportCapabilities{Streaming: yes(), Websocket: no()}},
		Surfaces: []Surface{
			SurfaceThreads, SurfaceThreadRuns, SurfaceRuns, SurfaceTools, SurfaceSkills, SurfaceSkillEditor,
			SurfaceRoutines, SurfaceAttachments, SurfaceTranscribe, SurfaceConnectors, SurfaceMCPApps,
			SurfaceWidgets, SurfaceMentions,
		},
		MaxContextChars: 20000,
	}
	rec := capabilitiesOf(t, doc)
	want := `{"transport":{"streaming":true,"websocket":false},"contractVersion":1,"surfaces":["threads",` +
		`"thread-runs","runs","tools","skills","skill-editor","routines","attachments","transcribe",` +
		`"connectors","mcp-apps","widgets","mentions"],"maxContextChars":20000}`
	if rec.Code != http.StatusOK || rec.Body.String() != want {
		t.Errorf("%d\n%s\nwant\n%s", rec.Code, rec.Body, want)
	}
	if h := rec.Header(); h.Get("Content-Type") != "application/json" || h.Get("Cache-Control") != "private, no-cache" {
		t.Errorf("headers %v", h)
	}
	writeDirectoryFixture(t, "capabilities-document.json", rec.Body.Bytes())
}

func TestASurfaceTheHostDoesNotMountIsNotNamed(t *testing.T) {
	if got := capabilitiesOf(t, CapabilitiesDocument{Surfaces: []Surface{SurfaceThreads}}).Body.String(); got != `{"contractVersion":1,"surfaces":["threads"]}` {
		t.Errorf("got %s", got)
	}
	if got := capabilitiesOf(t, CapabilitiesDocument{}).Body.String(); got != `{"contractVersion":1,"surfaces":[]}` {
		t.Errorf("no surfaces: %s", got)
	}
}

func TestTheCapabilitiesDocumentRefusesACallerItCannotName(t *testing.T) {
	for status, id := range map[int]func(context.Context) (string, error){
		http.StatusUnauthorized: func(context.Context) (string, error) { return "", nil },
		http.StatusForbidden:    func(context.Context) (string, error) { return "", services.ErrPermission },
	} {
		h, err := CapabilitiesHandler(CapabilitiesDocument{Surfaces: []Surface{SurfaceMentions}}, id)
		if err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		if rec.Code != status || strings.Contains(rec.Body.String(), "mentions") {
			t.Errorf("%d %s, want %d", rec.Code, rec.Body, status)
		}
	}
}

func TestTheCapabilitiesDocumentAnswersOnlyGet(t *testing.T) {
	h, err := CapabilitiesHandler(CapabilitiesDocument{}, func(context.Context) (string, error) { return "alice", nil })
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/", nil))
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != http.MethodGet {
		t.Errorf("%d %v", rec.Code, rec.Header())
	}
}

func TestABadCapabilitiesDocumentIsRefused(t *testing.T) {
	for name, doc := range map[string]CapabilitiesDocument{
		"blank":     {Surfaces: []Surface{""}},
		"repeated":  {Surfaces: []Surface{SurfaceRuns, SurfaceMentions, SurfaceRuns}},
		"negative":  {MaxContextChars: -1},
		"no encode": {Capabilities: Capabilities{Custom: map[string]any{"f": func() {}}}},
		"bad items": {Capabilities: Capabilities{Tools: &ToolsCapabilities{Items: json.RawMessage(`{`)}}},
	} {
		if h, err := CapabilitiesHandler(doc, userFromContext); h != nil || err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if _, err := CapabilitiesHandler(CapabilitiesDocument{}, nil); err == nil {
		t.Error("a nil userID was accepted")
	}
}

func TestTheEntryLeavesOutTheMentionsAndDocumentURLsWhenUnset(t *testing.T) {
	if body := dirGet(t, twoAgents(t), "/agents", "alice").Body.String(); strings.Contains(body, "mentions_url") ||
		strings.Contains(body, "capabilities_url") {
		t.Errorf("unset, yet listed: %s", body)
	}
	h := twoAgents(t, func(a *DirectoryAgent) {
		a.MentionsURL, a.CapabilitiesURL = "/support/mentions/", "/support/capabilities/"
	})
	rec := dirGet(t, h, "/agents", "alice")
	want := `"transcribe_url":null,"mentions_url":"/support/mentions/","capabilities_url":"/support/capabilities/","capabilities":{`
	if body := rec.Body.String(); strings.Count(body, want) != 1 || strings.Count(body, "mentions_url") != 1 {
		t.Errorf("got %s", body)
	}
	writeDirectoryFixture(t, "agents-mentions.json", rec.Body.Bytes())
}
