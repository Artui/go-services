// Package aguiadk serves an ADK agent over AG-UI: one aguix run is one ADK
// invocation, rebuilt from the conversation the client sends.
//
// A call that ADK's tool confirmation gates ends the run on an AG-UI interrupt,
// and the client's answer in the next run's resume runs or denies it; Approval
// gates the specs that declare themselves destructive.
//
// The client's shared state seeds the session's state, and the agent's writes
// to it stream back as STATE_SNAPSHOT and STATE_DELTA.
//
// A model's thinking streams as REASONING frames, each message sealed with the
// signed blocks it holds, and the next run hands every block back unchanged.
// PublishInvalidation tells the page which of its resources a call changed,
// and PublishSuggestions, PublishChart and PublishCompaction send the activities
// the web component draws; what a call publishes goes out after its own result.
// A sub-agent that agenttool runs is announced with SUBAGENT_STARTED, ends in
// SUBAGENT_FINISHED or SUBAGENT_ERROR, and reports its calls as they happen.
//
// # Running a resumed call once
//
// The bridge on its own keeps no state, so an identical resume sent twice runs
// the call twice, under the same tool-call id both times. WithThreadStore
// refuses the second once the first has finished, since the stored thread then
// answers the call, but two sent at once can still both run, unless the store
// is also a RunStore (aguistore's are): the bridge then claims the interrupts a
// resume answers before it runs, and refuses the resume that loses the claim
// with RUN_ERROR. Without one, a spec that must not repeat its effect keys
// idempotency on that id: an adkx.Principal returns
// agent.Context's FunctionCallID with the user, the registry's resolver puts
// them in Deps, and the spec records the pair under a unique constraint in the
// transaction that does the work. Key on the user too, because without a thread
// store a resume's id comes from the history the client posts: it is only as
// trustworthy as the client, and a client that changes it gets a new key. This
// guards against a repeated request, not against a hostile client.
//
// # Skills and attachments
//
// WithSkills gives the agent skills the user picks as /name from the web
// component's palette: skills declared in Go, and the skills of ADK's
// skilltoolset sources, such as skill.NewFileSystemSource over a directory of
// SKILL.md files. SkillCatalog serves the same skills and sources to the
// component's data-skills-url, listing names and descriptions and never a
// body, so the palette lists what a run resolves:
//
//	src := skill.NewFileSystemSource(os.DirFS("skills"))
//	agent, _ := aguiadk.New(root, aguiadk.WithSkills(nil, src))
//	mux.Handle("GET /skills/", aguiadk.SkillCatalog(nil, src))
//
// WithAttachments reads the files a user message carries, the refs the
// component's data-attachments-url upload answered, and gives them to the model
// as inline data; aguistore.Attachments serves that upload route.
//
// # Mentions
//
// WithMentions tells the agent what the user picked after a trigger character
// such as @, and MentionCatalog serves the component's data-mentions-url from
// the same sources. A source searches what a user may see, and resolves again on
// every run what the conversation mentions:
//
//	people := aguiadk.MentionSource{Name: "people", Trigger: '@', Kinds: []string{"person"},
//		Search: searchPeople, Resolve: tellPeople}
//	agent, _ := aguiadk.New(root, aguiadk.WithUserID(userID), aguiadk.WithMentions(people))
//	menu, _ := aguiadk.MentionCatalog(userID, people)
//	mux.Handle("GET /mentions/", menu)
//
// # Long-term memory
//
// WithMemory gives the agent an ADK memory.Service, so its load_memory and
// preload_memory tools recall the user's earlier threads. The search is scoped
// to the run's user, the one WithUserID names, so one user never recalls
// another's conversation. Each finished run adds the thread's conversation so
// far, once: a run that fails, or stops on an interrupt or a browser call, adds
// nothing, and the run that resumes it adds the thread when it finishes. ADK's
// memory.InMemoryService keeps memory for the life of the process;
// aguistore.OpenADKMemory keeps it in the same databases as aguistore's SQL
// store. Both replace a thread added again, keeping only its latest version.
// The agent needs ADK's loadmemorytool or preloadmemorytool to recall
// anything, and under Anonymous every caller shares one memory. A store opened
// with aguistore.WithMemory deletes a thread's memory with the thread; ADK's
// in-memory service has no delete, so what it holds outlives the thread.
//
// # Prompt caching and large results
//
// ADK's anthropicmodel (v2.8.0) caches only when ClientConfig.PromptCache is
// set. It then marks the last tool, the system block and the last cacheable
// message block on every model call, so each round's new tool output, a large
// page of results included, is written to the cache once and read by later
// rounds. At Anthropic's 5-minute prices (a write costs 1.25 times the input
// price, a read 0.1 times) that beats no caching for all but the output no
// later round reads. A consumer observed about 160k cache-write tokens, which
// they put at $0.44, in a run that paged for five rounds; both figures are
// their observation, not reproduced here.
//
// To check yours, compare cachedInputTokens with cacheWriteInputTokens in the
// usage of RUN_FINISHED, which sums the run's model calls. Writes that stay
// near the input while reads stay near zero mean the prefix is being rewritten
// every round. Rule out an expired cache lifetime and an instruction or tool
// list that changes between calls; what is left means this bridge is not
// rebuilding a byte-stable prefix, which is a defect worth reporting with a
// recorded request.
package aguiadk
