package aguistore

import (
	"bytes"
	"cmp"
	"encoding/json"
	"slices"
)

// wireEvent is a logged event decoded for the fold, numbers kept as written.
type wireEvent map[string]any

// openers pairs each event that opens an item the client's verifier tracks
// with the key naming the item and the events that close it, as django-ag-ui's
// replay head does; aguix streams no steps, so a log holds none.
var openers = map[string]struct {
	key     string
	closers []string
}{
	"TEXT_MESSAGE_START":      {"messageId", []string{"TEXT_MESSAGE_END"}},
	"TOOL_CALL_START":         {"toolCallId", []string{"TOOL_CALL_END"}},
	"REASONING_START":         {"messageId", []string{"REASONING_END"}},
	"REASONING_MESSAGE_START": {"messageId", []string{"REASONING_MESSAGE_END"}},
	"SUBAGENT_STARTED":        {"subagentRunId", []string{"SUBAGENT_FINISHED", "SUBAGENT_ERROR"}},
}

// closerOf names the opener each closing event ends.
var closerOf = func() map[string]string {
	out := map[string]string{}
	for opener, o := range openers {
		for _, closer := range o.closers {
			out[closer] = opener
		}
	}
	return out
}()

func terminal(kind string) bool { return kind == "RUN_FINISHED" || kind == "RUN_ERROR" }

func decodeFrame(raw []byte) wireEvent {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var f wireEvent
	if decoder.Decode(&f) != nil || f == nil {
		return wireEvent{}
	}
	return f
}

func (f wireEvent) str(key string) string {
	s, _ := f[key].(string)
	return s
}

// replayHead is the start of a replay from after: the run's first frame, a
// MESSAGES_SNAPSHOT of the conversation and the run's messages as they stood
// at the cut, then the opener of each item still open there; and the cut, the
// last sequence number the head stands for. The cut never passes the run's
// terminal frame, so a replay from past the end still ends on it.
func replayHead(log []LogEntry, stored []wireEvent, after int64) ([][]byte, int64) {
	if len(log) == 0 {
		return nil, 0
	}
	cut := after
	whole, prefix := newFold(), newFold()
	for _, entry := range log {
		if f := decodeFrame(entry.Event); terminal(f.str("type")) {
			cut = min(cut, entry.Seq-1)
			break
		}
	}
	cut = max(min(cut, log[len(log)-1].Seq), log[0].Seq)
	for _, entry := range log[1:] {
		f := decodeFrame(entry.Event)
		whole.add(f, entry.Event)
		if entry.Seq <= cut {
			prefix.add(f, entry.Event)
		}
	}
	first := decodeFrame(log[0].Event)
	input, _ := first["input"].(map[string]any)
	echoed, _ := input["messages"].([]any)
	ran := whole.ids()
	var messages []wireEvent
	for _, m := range slices.Concat(stored, wireEvents(echoed)) {
		if id, _ := m["id"].(string); !ran[id] {
			messages = append(messages, m)
		}
	}
	snapshot, _ := json.Marshal(map[string]any{
		"type": "MESSAGES_SNAPSHOT", "messages": unique(slices.Concat(messages, prefix.messages)),
	})
	return slices.Concat([][]byte{log[0].Event, snapshot}, prefix.reopen()), cut
}

func wireEvents(values []any) []wireEvent {
	out := make([]wireEvent, 0, len(values))
	for _, v := range values {
		if m, ok := v.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func unique(messages []wireEvent) []wireEvent {
	seen := map[any]bool{}
	out := []wireEvent{}
	for _, m := range messages {
		if !seen[m["id"]] {
			seen[m["id"]] = true
			out = append(out, m)
		}
	}
	return out
}

// fold is the client reducer's view of a run's frames: the messages they
// build, and the items still open with the frame that opened each.
type fold struct {
	messages []wireEvent
	open     map[[2]string]opened
	seen     int
}

type opened struct {
	order int
	event wireEvent
	raw   []byte
}

func newFold() *fold { return &fold{open: map[[2]string]opened{}} }

func (f *fold) ids() map[string]bool {
	out := map[string]bool{}
	for _, m := range f.messages {
		id, _ := m["id"].(string)
		out[id] = true
	}
	return out
}

func (f *fold) add(event wireEvent, raw []byte) {
	kind := event.str("type")
	f.seen++
	if _, ok := openers[kind]; ok {
		f.open[[2]string{kind, itemKey(kind, event)}] = opened{order: f.seen, event: event, raw: raw}
	} else if opener, ok := closerOf[kind]; ok {
		delete(f.open, [2]string{opener, itemKey(opener, event)})
	}
	f.reduce(kind, event)
}

// itemKey is what the verifier keys an item by.
func itemKey(opener string, event wireEvent) string { return event.str(openers[opener].key) }

// opens lists the open items' openers in the order they opened.
func (f *fold) opens() []opened {
	out := make([]opened, 0, len(f.open))
	for _, o := range f.open {
		out = append(out, o)
	}
	slices.SortFunc(out, func(a, b opened) int { return a.order - b.order })
	return out
}

// reopen is each open item's opener, a tool call's followed by its arguments
// so far in one TOOL_CALL_ARGS.
func (f *fold) reopen() [][]byte {
	var out [][]byte
	for _, o := range f.opens() {
		out = append(out, o.raw)
		if o.event.str("type") != "TOOL_CALL_START" {
			continue
		}
		call := f.call(o.event.str("toolCallId"))
		if args := call.str("arguments"); args != "" {
			encoded, _ := json.Marshal(tag(wireEvent{
				"type": "TOOL_CALL_ARGS", "toolCallId": o.event.str("toolCallId"), "delta": args,
			}, o.event))
			out = append(out, encoded)
		}
	}
	return out
}

func (f *fold) reduce(kind string, event wireEvent) {
	switch kind {
	case "TEXT_MESSAGE_START":
		f.message(event.str("messageId"), cmp.Or(event.str("role"), "assistant"), event)
	case "REASONING_MESSAGE_START":
		f.message(event.str("messageId"), "reasoning", event)
	case "TEXT_MESSAGE_CONTENT", "REASONING_MESSAGE_CONTENT":
		if m := f.byID(event.str("messageId")); m != nil {
			m["content"] = m.str("content") + event.str("delta")
		}
	case "TOOL_CALL_START":
		f.startCall(event)
	case "TOOL_CALL_ARGS":
		if call := f.call(event.str("toolCallId")); call != nil {
			call["arguments"] = call.str("arguments") + event.str("delta")
		}
	case "TOOL_CALL_RESULT":
		f.messages = append(f.messages, tag(wireEvent{
			"id": event.str("messageId"), "toolCallId": event.str("toolCallId"),
			"role": cmp.Or(event.str("role"), "tool"), "content": event["content"],
		}, event))
	}
}

func (f *fold) message(id, role string, event wireEvent) {
	f.messages = append(f.messages, tag(wireEvent{"id": id, "role": role, "content": ""}, event))
}

// startCall files a call under its parent assistant message, or under a new
// one when the parent is missing or not the assistant's, as the client does.
func (f *fold) startCall(event wireEvent) {
	id, parentID := event.str("toolCallId"), event.str("parentMessageId")
	parent := f.byID(parentID)
	if parent == nil || parent.str("role") != "assistant" {
		fallback := parentID
		if parent != nil || parentID == "" {
			fallback = id
		}
		parent = tag(wireEvent{"id": fallback, "role": "assistant", "toolCalls": []any{}}, event)
		f.messages = append(f.messages, parent)
	}
	calls, _ := parent["toolCalls"].([]any)
	call := wireEvent{"id": id, "type": "function", "function": wireEvent{"name": event.str("toolCallName"), "arguments": ""}}
	parent["toolCalls"] = append(calls, call)
}

func (f *fold) byID(id string) wireEvent {
	if id == "" {
		return nil
	}
	for _, m := range f.messages {
		if m.str("id") == id {
			return m
		}
	}
	return nil
}

// call is the function of the call id names, or nil.
func (f *fold) call(id string) wireEvent {
	for _, m := range f.messages {
		calls, _ := m["toolCalls"].([]any)
		for _, c := range calls {
			if call, _ := c.(wireEvent); call.str("id") == id {
				fn, _ := call["function"].(wireEvent)
				return fn
			}
		}
	}
	return nil
}

// tag carries event's sub-agent onto target, as the client attributes it.
func tag(target, event wireEvent) wireEvent {
	if id, ok := event["subagentRunId"].(string); ok {
		target["subagentRunId"] = id
	}
	return target
}
