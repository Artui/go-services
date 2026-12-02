package conformance_test

import (
	"encoding/json"
	"strings"
	"testing"

	services "github.com/Artui/go-services"
	"github.com/Artui/go-services/conformance"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type noteIn struct {
	Title string `json:"title"`
	Note  string `json:"note" services:"hidden"`
}

// A hidden argument is a readable view's concern only: both agent transports
// still offer it to the model, marked, and required.
func TestAHiddenArgumentIsStillOfferedToTheModel(t *testing.T) {
	reg := conformance.Registry()
	services.MustRegister(reg, services.Spec[conformance.Deps, noteIn, noteIn]{
		Name: "file_note", Kind: services.Mutation,
		Run: func(_ services.Ctx[conformance.Deps], in noteIn) (noteIn, error) { return in, nil },
	})
	const marked = `"note":{"type":"string","x-hidden":true}`
	const required = `"required":["title","note"]`

	listed, err := mountMCPX(t, reg).ListTools(t.Context(), &mcp.ListToolsParams{})
	if err != nil {
		t.Fatal(err)
	}
	var mcpSchema []byte
	for _, tool := range listed.Tools {
		if tool.Name == "file_note" {
			mcpSchema, _ = json.Marshal(tool.InputSchema)
		}
	}
	if !strings.Contains(string(mcpSchema), marked) || !strings.Contains(string(mcpSchema), required) {
		t.Errorf("mcpx offered %s", mcpSchema)
	}

	adkSchema, err := json.Marshal(mountADKX(t, reg)["file_note"].Declaration().ParametersJsonSchema)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(adkSchema), marked) || !strings.Contains(string(adkSchema), required) {
		t.Errorf("adkx offered %s", adkSchema)
	}
}
