package aguistore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	services "github.com/Artui/go-services"
)

// DirectoryAgent is one agent of a Directory: what agents/ lists of it, and
// the threads inbox/ reads for it.
//
// Endpoint and each URL are where the host serves that route, an empty URL
// listed as null. ThreadsURL is where Handler is mounted for Store; RunsURL is
// the runs index, Endpoint followed by runs/ when Endpoint is a Runs handler
// with WithCheckpoints, and otherwise empty unless the host serves one. Endpoint
// is a Runs handler when Resumable is set.
//
// MentionsURL is where aguiadk.MentionCatalog is mounted and CapabilitiesURL
// where CapabilitiesHandler is. The entry leaves out either one when empty,
// rather than list it as null.
type DirectoryAgent struct {
	ID          string
	Name        string
	Description string
	Endpoint    string

	ToolsURL       string
	ThreadsURL     string
	RunsURL        string
	SkillsURL      string
	SkillEditorURL string
	RoutinesURL    string
	AttachmentsURL string
	TranscribeURL  string

	MentionsURL     string
	CapabilitiesURL string

	Capabilities Capabilities

	// Store is the agent's threads, nil for an agent that keeps none; UserID
	// resolves the caller as the agent's own Handler does, and an agent whose
	// UserID refuses the caller is left out of both routes.
	Store  Store
	UserID func(context.Context) (string, error)
	// Resumable gives a waiting inbox row its run_id: set it when Endpoint
	// answers POST resume/<run_id>/, as Runs.Handler does.
	Resumable bool
	// ListLimit caps the agent's share of the inbox, 100 when zero.
	ListLimit int
}

// Capabilities is what an agent declares of AG-UI's AgentCapabilities, under
// its camelCase keys. A key left nil is undeclared and is absent from the
// entry, never false.
type Capabilities struct {
	Identity       *IdentityCapabilities       `json:"identity,omitempty"`
	Transport      *TransportCapabilities      `json:"transport,omitempty"`
	Tools          *ToolsCapabilities          `json:"tools,omitempty"`
	Output         *OutputCapabilities         `json:"output,omitempty"`
	State          *StateCapabilities          `json:"state,omitempty"`
	MultiAgent     *MultiAgentCapabilities     `json:"multiAgent,omitempty"`
	Reasoning      *ReasoningCapabilities      `json:"reasoning,omitempty"`
	Multimodal     *MultimodalCapabilities     `json:"multimodal,omitempty"`
	Execution      *ExecutionCapabilities      `json:"execution,omitempty"`
	HumanInTheLoop *HumanInTheLoopCapabilities `json:"humanInTheLoop,omitempty"`
	Custom         map[string]any              `json:"custom,omitempty"`
}

// IdentityCapabilities is the agent's identity and metadata.
type IdentityCapabilities struct {
	Name             string         `json:"name,omitempty"`
	Type             string         `json:"type,omitempty"`
	Description      string         `json:"description,omitempty"`
	Version          string         `json:"version,omitempty"`
	Provider         string         `json:"provider,omitempty"`
	DocumentationURL string         `json:"documentationUrl,omitempty"`
	Metadata         map[string]any `json:"metadata,omitempty"`
}

// TransportCapabilities is the transports the agent supports.
type TransportCapabilities struct {
	Streaming         *bool `json:"streaming,omitempty"`
	Websocket         *bool `json:"websocket,omitempty"`
	HTTPBinary        *bool `json:"httpBinary,omitempty"`
	PushNotifications *bool `json:"pushNotifications,omitempty"`
	Resumable         *bool `json:"resumable,omitempty"`
}

// ToolsCapabilities is the agent's tools, Items as AG-UI's Tool objects.
type ToolsCapabilities struct {
	Supported      *bool           `json:"supported,omitempty"`
	Items          json.RawMessage `json:"items,omitempty"`
	ParallelCalls  *bool           `json:"parallelCalls,omitempty"`
	ClientProvided *bool           `json:"clientProvided,omitempty"`
}

// OutputCapabilities is the output formats the agent supports.
type OutputCapabilities struct {
	StructuredOutput   *bool    `json:"structuredOutput,omitempty"`
	SupportedMimeTypes []string `json:"supportedMimeTypes,omitempty"`
}

// StateCapabilities is the agent's state and memory management.
type StateCapabilities struct {
	Snapshots       *bool `json:"snapshots,omitempty"`
	Deltas          *bool `json:"deltas,omitempty"`
	Memory          *bool `json:"memory,omitempty"`
	PersistentState *bool `json:"persistentState,omitempty"`
}

// MultiAgentCapabilities is the agent's delegation, Subagents as AG-UI's
// SubagentInfo objects.
type MultiAgentCapabilities struct {
	Supported  *bool           `json:"supported,omitempty"`
	Delegation *bool           `json:"delegation,omitempty"`
	Handoffs   *bool           `json:"handoffs,omitempty"`
	Subagents  json.RawMessage `json:"subagents,omitempty"`
}

// ReasoningCapabilities is the reasoning the agent streams.
type ReasoningCapabilities struct {
	Supported *bool `json:"supported,omitempty"`
	Streaming *bool `json:"streaming,omitempty"`
	Encrypted *bool `json:"encrypted,omitempty"`
}

// MultimodalCapabilities is the media the agent takes and gives.
type MultimodalCapabilities struct {
	Input  *MultimodalInputCapabilities  `json:"input,omitempty"`
	Output *MultimodalOutputCapabilities `json:"output,omitempty"`
}

// MultimodalInputCapabilities is the media the agent takes.
type MultimodalInputCapabilities struct {
	Image *bool `json:"image,omitempty"`
	Audio *bool `json:"audio,omitempty"`
	Video *bool `json:"video,omitempty"`
	PDF   *bool `json:"pdf,omitempty"`
	File  *bool `json:"file,omitempty"`
}

// MultimodalOutputCapabilities is the media the agent gives.
type MultimodalOutputCapabilities struct {
	Image *bool `json:"image,omitempty"`
	Audio *bool `json:"audio,omitempty"`
}

// ExecutionCapabilities is the agent's code execution and its limits.
type ExecutionCapabilities struct {
	CodeExecution    *bool    `json:"codeExecution,omitempty"`
	Sandboxed        *bool    `json:"sandboxed,omitempty"`
	MaxIterations    *int     `json:"maxIterations,omitempty"`
	MaxExecutionTime *float64 `json:"maxExecutionTime,omitempty"`
}

// HumanInTheLoopCapabilities is how the agent involves a person.
type HumanInTheLoopCapabilities struct {
	Supported        *bool `json:"supported,omitempty"`
	Approvals        *bool `json:"approvals,omitempty"`
	Interventions    *bool `json:"interventions,omitempty"`
	Feedback         *bool `json:"feedback,omitempty"`
	Interrupts       *bool `json:"interrupts,omitempty"`
	ApproveWithEdits *bool `json:"approveWithEdits,omitempty"`
}

// Directory serves several agents' directory and shared inbox, as
// django-ag-ui's AgentsDirectory does, the routes the web component's
// <ag-ui-agents> reads, matched by the path's last segment:
//
//   - GET agents/ lists {"agents": [{id, name, description, endpoint,
//     tools_url, threads_url, runs_url, skills_url, skill_editor_url,
//     routines_url, attachments_url, transcribe_url, mentions_url?,
//     capabilities_url?, capabilities}]}, one entry per agent the caller may
//     use, in the order given;
//   - GET inbox/ lists {"threads": [...]}, each such agent's thread rows as
//     its Handler lists them, plus agent_id and, for a Resumable agent's
//     waiting row, run_id; newest first, ties in the order given. ?limit caps
//     each agent's share, never more than its ListLimit, and nothing is cut
//     across agents. With Accept: text/event-stream it is a watch, as
//     Handler's list is.
//
// Both answer with an ETag that If-None-Match answers with 304. When every
// agent refuses the caller the answer is 401, or 403 when each refusal wraps
// services.ErrPermission. Every agent needs an ID, unique, an Endpoint and a
// UserID.
func Directory(agents ...DirectoryAgent) (http.Handler, error) {
	if len(agents) == 0 {
		return nil, errors.New("aguistore: Directory needs an agent")
	}
	seen := map[string]bool{}
	for _, a := range agents {
		switch {
		case a.ID == "" || a.Endpoint == "" || a.UserID == nil:
			return nil, fmt.Errorf("aguistore: Directory agent %q needs an ID, an Endpoint and a UserID", a.ID)
		case seen[a.ID]:
			return nil, fmt.Errorf("aguistore: Directory agent %q is repeated", a.ID)
		}
		seen[a.ID] = true
	}
	return &directory{agents: slices.Clone(agents), watchTiming: defaultWatchTiming}, nil
}

type directory struct {
	agents []DirectoryAgent
	watchTiming
}

// agentEntry is one agents/ entry; its URLs are null for a route not served,
// but for the last two, which are absent.
type agentEntry struct {
	ID             string       `json:"id"`
	Name           string       `json:"name"`
	Description    string       `json:"description"`
	Endpoint       string       `json:"endpoint"`
	ToolsURL       *string      `json:"tools_url"`
	ThreadsURL     *string      `json:"threads_url"`
	RunsURL        *string      `json:"runs_url"`
	SkillsURL      *string      `json:"skills_url"`
	SkillEditorURL *string      `json:"skill_editor_url"`
	RoutinesURL    *string      `json:"routines_url"`
	AttachmentsURL *string      `json:"attachments_url"`
	TranscribeURL  *string      `json:"transcribe_url"`
	MentionsURL    string       `json:"mentions_url,omitempty"`
	DocumentURL    string       `json:"capabilities_url,omitempty"`
	Capabilities   Capabilities `json:"capabilities"`
}

func (d *directory) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.Trim(r.URL.Path, "/")
	route := path[strings.LastIndex(path, "/")+1:]
	if route != "agents" && route != "inbox" {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	if r.Method != http.MethodGet {
		notAllowed(w, "GET")
		return
	}
	admitted, denied := d.admit(r.Context())
	if len(admitted) == 0 {
		writeError(w, denied, http.StatusText(denied))
		return
	}
	var (
		body []byte
		etag string
		err  error
	)
	if route == "agents" {
		body, etag, err = d.listAgents(admitted)
	} else {
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		next := func() ([]byte, string, error) { return d.inbox(r.Context(), admitted, limit) }
		if body, etag, err = next(); err == nil && strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
			if f, ok := w.(http.Flusher); ok {
				d.stream(w, f, r, body, etag, next)
				return
			}
		}
	}
	if err != nil {
		storeError(w, err)
		return
	}
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "private, no-cache")
	w.Header().Add("Vary", "Accept")
	if matches(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}

// admitted is an agent the caller may use, and who the caller is to it.
type admitted struct {
	agent *DirectoryAgent
	user  string
}

// admit resolves the caller for each agent, and the status to refuse with
// when none admits: 401, unless every refusal was a permission error.
func (d *directory) admit(ctx context.Context) ([]admitted, int) {
	var in []admitted
	denied := http.StatusForbidden
	for i := range d.agents {
		a := &d.agents[i]
		user, err := a.UserID(ctx)
		if err == nil && user != "" {
			in = append(in, admitted{agent: a, user: user})
		} else if !errors.Is(err, services.ErrPermission) {
			denied = http.StatusUnauthorized
		}
	}
	return in, denied
}

func (d *directory) listAgents(in []admitted) ([]byte, string, error) {
	entries := make([]agentEntry, 0, len(in))
	for _, ad := range in {
		a := ad.agent
		entries = append(entries, agentEntry{
			ID: a.ID, Name: a.Name, Description: a.Description, Endpoint: a.Endpoint,
			ToolsURL: served(a.ToolsURL), ThreadsURL: served(a.ThreadsURL), RunsURL: served(a.RunsURL),
			SkillsURL: served(a.SkillsURL), SkillEditorURL: served(a.SkillEditorURL),
			RoutinesURL: served(a.RoutinesURL), AttachmentsURL: served(a.AttachmentsURL),
			TranscribeURL: served(a.TranscribeURL), MentionsURL: a.MentionsURL,
			DocumentURL: a.CapabilitiesURL, Capabilities: a.Capabilities,
		})
	}
	return tagged(map[string]any{"agents": entries})
}

// served is url, or nil for a route the agent does not serve.
func served(url string) *string {
	if url == "" {
		return nil
	}
	return &url
}
