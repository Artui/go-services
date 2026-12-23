// Package aguistore keeps AG-UI threads for a server: each user's
// conversations, listed, read back, renamed and deleted over the HTTP routes
// the web component's data-threads-url reads.
//
// A Store holds a thread's messages under the ids the wire gave them, keyed by
// user and thread, so one user is never answered with another's thread. Memory
// keeps them for the life of the process; SQL keeps them in database/sql
// tables and outlives it, in SQLite by default, or in Postgres or
// MySQL with WithDialect. Both satisfy aguiadk's ThreadStore,
// so the bridge saves each run through either, error handling left out here:
//
//	store, _ := aguistore.OpenSQL(ctx, db)
//	agent, _ := aguiadk.New(root, aguiadk.WithUserID(userID), aguiadk.WithThreadStore(store))
//	runs, _ := aguix.Handler(agent)
//	mux.Handle("/agent/", runs)
//	mux.Handle("/threads/", http.StripPrefix("/threads", aguistore.Handler(store, userID)))
//
// Pass the same userID function to both, so the routes answer for the user the
// runs were saved under.
//
// Both are also a RunStore, so the bridge records each run's status through
// them: the list then carries each thread's status, the reason a failed one
// failed, the interrupts a waiting one parked on as RUN_FINISHED sent them, and
// last_read_at, which POST /<id>/read/ stamps. A parked approval therefore
// survives a reload, and a resume claims the park, so the same answer sent twice
// runs the call once. The list is also a watch: a GET that accepts
// text/event-stream is answered with the list again each time it changes (see
// WithWatch). Each stored activity's last snapshot is in the thread, where the
// run sent it.
//
// Both are also a RunLog, so a run can be read back after the request that
// started it. Runs logs every frame aguix streams; GET /<id>/events/ replays
// the thread's run from any point as SSE, then follows it to its end, and
// POST /<id>/cancel/ stops it. A second tab, or a follower that dropped,
// picks the run up where it was; a run whose own client leaves ends, and
// replays as interrupted, unless it detached. Runs.Handler serves the agent:
// a second start on a busy thread answers 409, a run that asks to detach
// outlives its request under WithDetach, so a reload picks it up, and POST
// resume/<run_id>/ answers a parked run:
//
//	live := aguistore.NewRuns(store, userID, aguistore.WithDetach(time.Hour))
//	runs, _ := live.Handler(agent)
//	threads := aguistore.Handler(store, userID, aguistore.WithRuns(live))
//
// Under WithRuns a waiting thread's row also names the run_id to resume.
//
// WithCheckpoints has the same handler list a user's runs, fork one and resume
// a finished one, for the web component's data-runs-url (see Runs.Handler). It
// keeps what each run left its thread with, so the store stays the one the
// agent saves to: a run saved elsewhere is listed and cannot be continued.
// Mounted at /agent/ as here, the attribute is /agent/runs/. The page needs
// data-threads-url too, where the component reads a fork back, and the component
// at 0.42.0 or later, whose fork opens a new conversation:
//
//	live := aguistore.NewRuns(store, userID, aguistore.WithCheckpoints())
//	runs, _ := live.Handler(agent)
//	mux.Handle("/agent/", runs)
//
// A point lasts as long as its thread, so a turn the user edited away can still
// be forked until the thread is deleted. Runs made before the option are not
// listed. Upgrade every process that shares the database before turning it on:
// one on a release before v0.6.0 deletes a thread and leaves its points. With
// WithMemory, a fork files the turns it shares again, so a search can return
// them twice and deleting the source leaves the fork's copy.
//
// Directory lists the agents a user may reach at GET agents/, with the
// capabilities each declares, and merges their threads into one inbox at GET
// inbox/, newest first. Mount it once; each DirectoryAgent's ThreadsURL is
// where its Handler is mounted, and Resumable says its Endpoint is a
// Runs.Handler:
//
//	home, _ := aguistore.Directory(aguistore.DirectoryAgent{ID: "support",
//		Endpoint: "/agent/", ThreadsURL: "/threads/", Resumable: true,
//		Store: store, UserID: userID})
//	mux.Handle("/home/", home)
//
// CapabilitiesHandler serves the web component's data-capabilities-url: what the
// agent declares, and every surface the host mounts, so the chat hides the
// controls of the rest.
//
// ADKMemory is ADK's long-term memory in a third table, for aguiadk's
// WithMemory: load_memory and preload_memory then recall a user's earlier
// threads, from the same database. Open the stores with WithMemory naming it,
// so deleting a thread deletes what the agent remembers of it too:
//
//	mem, _ := aguistore.OpenADKMemory(ctx, db)
//	store, _ := aguistore.OpenSQL(ctx, db, aguistore.WithMemory(mem, aguiadk.AppName))
//	agent, _ := aguiadk.New(root, aguiadk.WithUserID(userID),
//		aguiadk.WithThreadStore(store), aguiadk.WithMemory(mem))
//
// Both are also an AttachmentStore, keeping the files a user uploads (SQL in a
// fourth table, bytes and all). Attachments serves the upload route the web
// component's data-attachments-url posts to, refusing a file past its size cap
// with 413 and a type outside its allow-list with 415; aguiadk's
// WithAttachments reads the files back, so the model sees each one a message
// carries. An AttachmentStore over object storage is two methods:
//
//	mux.Handle("/attachments/", http.StripPrefix("/attachments", aguistore.Attachments(store, userID)))
//	agent, _ := aguiadk.New(root, aguiadk.WithUserID(userID), aguiadk.WithAttachments(store))
//
// A thread's deletion leaves its files: an attachment belongs to its user, and
// the same ref may be sent again in another thread.
package aguistore
