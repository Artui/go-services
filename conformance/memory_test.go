package conformance_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Artui/go-services/aguiadk"
	"github.com/Artui/go-services/aguistore"
	"github.com/Artui/go-services/aguix"
	"google.golang.org/adk/v2/agent/llmagent"
	"google.golang.org/adk/v2/memory"
)

// The keys the bridge files a run's memory under are the ones a thread's
// delete forgets, so a deleted thread is not recalled.
func TestDeletingAThreadOverTheRouteForgetsWhatTheBridgeRemembered(t *testing.T) {
	ctx := context.Background()
	db, _ := openStore(t, filepath.Join(t.TempDir(), "agent.db"))
	mem, err := aguistore.OpenADKMemory(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	store, err := aguistore.OpenSQL(ctx, db, aguistore.WithMemory(mem, aguiadk.AppName))
	if err != nil {
		t.Fatal(err)
	}
	root, err := llmagent.New(llmagent.Config{Name: "greeter", Model: greeter{}})
	if err != nil {
		t.Fatal(err)
	}
	bridge, err := aguiadk.New(root, aguiadk.WithUserID(caller), aguiadk.WithThreadStore(store), aguiadk.WithMemory(mem))
	if err != nil {
		t.Fatal(err)
	}
	runs, err := aguix.Handler(bridge)
	if err != nil {
		t.Fatal(err)
	}
	in, _ := json.Marshal(aguix.RunInput{ThreadID: "th1", RunID: "r1", Messages: []aguix.Message{
		{ID: "u1", Role: "user", Content: aguix.TextContent("My locker code is 4417.")},
	}})
	w := httptest.NewRecorder()
	asUser("alice", runs).ServeHTTP(w, httptest.NewRequest("POST", "/", strings.NewReader(string(in))))
	if !strings.Contains(w.Body.String(), "RUN_FINISHED") {
		t.Fatalf("the run did not finish:\n%s", w.Body)
	}
	recalled := func() int {
		res, err := mem.SearchMemory(ctx, &memory.SearchRequest{AppName: aguiadk.AppName, UserID: "alice", Query: "locker"})
		if err != nil {
			t.Fatal(err)
		}
		return len(res.Memories)
	}
	if n := recalled(); n != 1 {
		t.Fatalf("the finished run left %d memories", n)
	}
	threads := asUser("alice", aguistore.Handler(store, caller))
	del := httptest.NewRecorder()
	threads.ServeHTTP(del, httptest.NewRequest("DELETE", "/th1/", nil))
	if del.Code >= 300 {
		t.Fatalf("the delete: %d %s", del.Code, del.Body)
	}
	if n := recalled(); n != 0 {
		t.Errorf("the deleted thread is still recalled: %d memories", n)
	}
}
