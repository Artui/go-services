package aguiadk_test

import (
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/Artui/go-services/aguiadk"
	"github.com/Artui/go-services/aguix"
	"google.golang.org/adk/v2/agent/llmagent"
	"google.golang.org/adk/v2/memory"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/adk/v2/tool/preloadmemorytool"
)

// A finished thread is added to memory, and preload_memory hands it to the
// model in the user's next thread. The agent carries the tool itself.
func ExampleWithMemory() {
	llm := &replyLLM{reply: "Noted."}
	root, err := llmagent.New(llmagent.Config{
		Name: "assistant", Model: llm, Tools: []tool.Tool{preloadmemorytool.New()},
	})
	if err != nil {
		log.Fatal(err)
	}
	bridge, err := aguiadk.New(root, aguiadk.WithUserID(aguiadk.Anonymous),
		aguiadk.WithMemory(memory.InMemoryService()))
	if err != nil {
		log.Fatal(err)
	}
	handler, err := aguix.Handler(bridge)
	if err != nil {
		log.Fatal(err)
	}
	for _, body := range []string{
		`{"threadId": "th1", "runId": "r1", "messages": [{"id": "u1", "role": "user", "content": "My locker code is 4417."}]}`,
		`{"threadId": "th2", "runId": "r2", "messages": [{"id": "u1", "role": "user", "content": "What is my locker code?"}]}`,
	} {
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/agent", strings.NewReader(body)))
	}
	fmt.Println(strings.Contains(llm.instruction(), "My locker code is 4417."))
	// Output:
	// true
}
