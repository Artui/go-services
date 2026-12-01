package aguistore_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"net/http/httptest"
	"os"
	"strings"
	"time"

	"github.com/Artui/go-services/aguistore"
	"github.com/Artui/go-services/aguix"
	_ "github.com/jackc/pgx/v5/stdlib"
)

// No Output, so it is compiled and not run: it needs a Postgres server.
func ExampleWithDialect() {
	db, err := sql.Open("pgx", os.Getenv("DATABASE_URL"))
	if err != nil {
		log.Fatal(err)
	}
	store, err := aguistore.OpenSQL(context.Background(), db, aguistore.WithDialect(aguistore.Postgres))
	if err != nil {
		log.Fatal(err)
	}
	_ = store
}

func ExampleWithWatch() {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	store := aguistore.NewMemory(aguistore.WithClock(func() time.Time { return at }))
	ctx, cancel := context.WithCancel(context.Background())
	_ = store.SaveThread(ctx, "alice", "th1", []aguix.Message{
		{ID: "u1", Role: "user", Content: aguix.TextContent("Where is my order?")},
	})
	userID := func(context.Context) (string, error) { return "alice", nil }
	handler := aguistore.Handler(store, userID, aguistore.WithWatch(time.Second, 10*time.Second, time.Minute))

	// The client has already left, so the watch ends after its first frame.
	cancel()
	r := httptest.NewRequestWithContext(ctx, "GET", "/", nil)
	r.Header.Set("Accept", "text/event-stream")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	_, data, _ := strings.Cut(w.Body.String(), "data: ")
	fmt.Println(w.Header().Get("Content-Type"))
	fmt.Println(strings.TrimSpace(data))
	// Output:
	// text/event-stream
	// {"threads":[{"thread_id":"th1","title":"Where is my order?","updated_at":"2026-01-02T03:04:05Z","preview":"Where is my order?","parent":null,"status":"idle","last_read_at":null}]}
}

func ExampleRunStore() {
	var store aguistore.RunStore = aguistore.NewMemory()
	ctx := context.Background()

	// A run parks the thread on an interrupt.
	_, _, _ = store.StartRun(ctx, "alice", "th1", "run-1", nil)
	_ = store.FinishRun(ctx, "alice", "th1", "run-1", aguistore.StatusWaiting, "",
		json.RawMessage(`[{"id":"int-1"}]`))

	// The same answer sent twice claims the park once.
	claimed, won, _ := store.StartRun(ctx, "alice", "th1", "run-2", []string{"int-1"})
	fmt.Println(won, string(claimed))
	_, won, _ = store.StartRun(ctx, "alice", "th1", "run-3", []string{"int-1"})
	fmt.Println(won)
	// Output:
	// true [{"id":"int-1"}]
	// false
}
