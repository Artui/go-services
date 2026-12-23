package aguistore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"

	services "github.com/Artui/go-services"
)

// contractVersion is the version of the web component's server contract that
// CapabilitiesHandler declares.
const contractVersion = 1

// Surface is a name the web component's server contract gives to a set of
// routes the chat may use.
type Surface string

// The surfaces the contract names, and what in this repository serves each. A
// surface that names nothing here is one a host serves itself.
const (
	// SurfaceThreads is Handler.
	SurfaceThreads Surface = "threads"
	// SurfaceThreadRuns is a thread's events/ and cancel/: Handler over a RunLog,
	// under WithRuns.
	SurfaceThreadRuns Surface = "thread-runs"
	// SurfaceRuns is Runs.Handler's runs/, under WithCheckpoints.
	SurfaceRuns Surface = "runs"
	// SurfaceTools is aguiadk.ToolCatalog.
	SurfaceTools Surface = "tools"
	// SurfaceSkills is aguiadk.SkillCatalog.
	SurfaceSkills      Surface = "skills"
	SurfaceSkillEditor Surface = "skill-editor"
	SurfaceRoutines    Surface = "routines"
	// SurfaceAttachments is Attachments.
	SurfaceAttachments Surface = "attachments"
	SurfaceTranscribe  Surface = "transcribe"
	SurfaceConnectors  Surface = "connectors"
	SurfaceMCPApps     Surface = "mcp-apps"
	SurfaceWidgets     Surface = "widgets"
	// SurfaceMentions is aguiadk.MentionCatalog.
	SurfaceMentions Surface = "mentions"
)

// CapabilitiesDocument is what a server tells the web component it serves, the
// answer to the chat's data-capabilities-url.
type CapabilitiesDocument struct {
	// Capabilities is what the agent declares of itself, as in its
	// DirectoryAgent.
	Capabilities Capabilities
	// Surfaces is every surface the host mounts for this agent. The chat hides
	// the controls of a surface left out, even one whose URL the page sets.
	Surfaces []Surface
	// MaxContextChars caps the page context the chat sends: with
	// aguiadk.WithRunContext it is aguiadk.MaxRunContextChars, which the run's
	// mentions share. Zero declares none.
	MaxContextChars int
}

// CapabilitiesHandler serves doc at the web component's data-capabilities-url,
// so the chat shows only the controls whose routes exist:
//
//	doc, err := aguistore.CapabilitiesHandler(aguistore.CapabilitiesDocument{
//		Surfaces: []aguistore.Surface{aguistore.SurfaceThreads, aguistore.SurfaceMentions},
//	}, userID)
//	mux.Handle("GET /capabilities/", doc)
//
// GET answers AG-UI's AgentCapabilities with the contract's version, surfaces
// and, when declared, maxContextChars. It cannot see what the host mounts, so
// Surfaces is the host's word. A caller userID refuses is answered 401, or 403
// when its error wraps services.ErrPermission.
//
// The document declares contract version 1, which promises that the run reads a
// tool message's metadata.outcome: an aguiadk agent does from aguiadk/v0.13.0,
// and an agent of the host's own must.
//
// It refuses a nil userID, a blank or repeated surface, a negative
// MaxContextChars and capabilities that do not encode. A name the contract does
// not have is allowed, since a later version may have it.
func CapabilitiesHandler(
	doc CapabilitiesDocument, userID func(context.Context) (string, error),
) (http.Handler, error) {
	if userID == nil {
		return nil, errors.New("aguistore: CapabilitiesHandler needs a userID")
	}
	if doc.MaxContextChars < 0 {
		return nil, fmt.Errorf("aguistore: MaxContextChars cannot be %d", doc.MaxContextChars)
	}
	surfaces := make([]Surface, 0, len(doc.Surfaces))
	for _, s := range doc.Surfaces {
		if s == "" || slices.Contains(surfaces, s) {
			return nil, fmt.Errorf("aguistore: surface %q is blank or repeated", s)
		}
		surfaces = append(surfaces, s)
	}
	body, err := json.Marshal(struct {
		Capabilities
		ContractVersion int       `json:"contractVersion"`
		Surfaces        []Surface `json:"surfaces"`
		MaxContextChars int       `json:"maxContextChars,omitempty"`
	}{doc.Capabilities, contractVersion, surfaces, doc.MaxContextChars})
	if err != nil {
		return nil, fmt.Errorf("aguistore: the capabilities do not encode: %w", err)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, err := userID(r.Context())
		switch {
		case errors.Is(err, services.ErrPermission):
			writeError(w, http.StatusForbidden, "forbidden")
		case err != nil || user == "":
			writeError(w, http.StatusUnauthorized, "unauthorized")
		case r.Method != http.MethodGet:
			notAllowed(w, http.MethodGet)
		default:
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "private, no-cache")
			_, _ = w.Write(body)
		}
	}), nil
}
