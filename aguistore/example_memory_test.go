package aguistore_test

import (
	"context"
	"database/sql"
	"fmt"
	"iter"
	"log"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/Artui/go-services/aguistore"
	"github.com/Artui/go-services/aguix"
	"google.golang.org/adk/v2/memory"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/session"
	"google.golang.org/genai"
	_ "modernc.org/sqlite"
)

// conversation is one finished thread as aguiadk adds it to memory.
type conversation struct{ user, id, text string }

func (c conversation) ID() string                { return c.id }
func (c conversation) AppName() string           { return "aguiadk" }
func (c conversation) UserID() string            { return c.user }
func (c conversation) State() session.State      { return nil }
func (c conversation) LastUpdateTime() time.Time { return time.Time{} }
func (c conversation) Events() session.Events {
	return events{{ID: c.id + "-1", Author: "user", LLMResponse: model.LLMResponse{
		Content: genai.NewContentFromText(c.text, genai.RoleUser),
	}}}
}

type events []*session.Event

func (e events) All() iter.Seq[*session.Event] { return slices.Values(e) }
func (e events) Len() int                      { return len(e) }
func (e events) At(i int) *session.Event       { return e[i] }

func ExampleOpenADKMemory() {
	dir, err := os.MkdirTemp("", "aguistore")
	if err != nil {
		log.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	db, err := sql.Open("sqlite", filepath.Join(dir, "agent.db"))
	if err != nil {
		log.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	ctx := context.Background()

	mem, err := aguistore.OpenADKMemory(ctx, db)
	if err != nil {
		log.Fatal(err)
	}
	// "aguiadk" is aguiadk.AppName, the app the bridge files each thread under.
	store, err := aguistore.OpenSQL(ctx, db, aguistore.WithMemory(mem, "aguiadk"))
	if err != nil {
		log.Fatal(err)
	}
	for _, c := range []conversation{
		{"alice", "th1", "My locker code is 4417."},
		{"alice", "th2", "Which locker is free?"},
		{"bob", "th1", "My locker code is 9000."},
	} {
		_ = store.SaveThread(ctx, c.user, c.id, []aguix.Message{{ID: "u1", Role: "user", Content: aguix.TextContent(c.text)}})
		if err := mem.AddSessionToMemory(ctx, c); err != nil {
			log.Fatal(err)
		}
	}
	recall := func() {
		res, err := mem.SearchMemory(ctx, &memory.SearchRequest{AppName: "aguiadk", UserID: "alice", Query: "locker code"})
		if err != nil {
			log.Fatal(err)
		}
		for _, e := range res.Memories {
			fmt.Println(e.Content.Parts[0].Text)
		}
	}
	recall()
	if err := store.DeleteThread(ctx, "alice", "th1"); err != nil {
		log.Fatal(err)
	}
	fmt.Println("after deleting th1:")
	recall()
	// Output:
	// My locker code is 4417.
	// Which locker is free?
	// after deleting th1:
	// Which locker is free?
}
