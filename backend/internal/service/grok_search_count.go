package service

import (
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const grokSearchCounterKey = "grok_native_search_counter"

type grokSearchCounter struct {
	aliases     map[string]*grokSearchCall
	clientTools map[string]bool
	count       int
}

type grokSearchCall struct{ parent *grokSearchCall }

func (call *grokSearchCall) root() *grokSearchCall {
	for call.parent != nil {
		if call.parent.parent != nil {
			call.parent = call.parent.parent
		}
		call = call.parent
	}
	return call
}

func newGrokSearchCounter(request []byte) *grokSearchCounter {
	t := &grokSearchCounter{aliases: make(map[string]*grokSearchCall), clientTools: make(map[string]bool)}
	gjson.GetBytes(request, "tools").ForEach(func(_, tool gjson.Result) bool {
		switch tool.Get("type").String() {
		case "function", "custom":
			name := firstNonEmpty(tool.Get("name").String(), tool.Get("function.name").String())
			t.clientTools[strings.ToLower(name)] = true
		}
		return true
	})
	return t
}

func grokSearchCounterFromContext(c *gin.Context) *grokSearchCounter {
	if c == nil {
		return nil
	}
	v, _ := c.Get(grokSearchCounterKey)
	t, _ := v.(*grokSearchCounter)
	return t
}

type grokSearchCounterSnapshot struct {
	aliases map[string]*grokSearchCall
	count   int
}

func (t *grokSearchCounter) snapshot() grokSearchCounterSnapshot {
	if t == nil || (t.count == 0 && len(t.aliases) == 0) {
		return grokSearchCounterSnapshot{}
	}
	roots := make(map[*grokSearchCall]*grokSearchCall, len(t.aliases))
	aliases := make(map[string]*grokSearchCall, len(t.aliases))
	for key, call := range t.aliases {
		if call == nil {
			continue
		}
		r := call.root()
		cloned := roots[r]
		if cloned == nil {
			cloned = &grokSearchCall{}
			roots[r] = cloned
		}
		aliases[key] = cloned
	}
	return grokSearchCounterSnapshot{
		aliases: aliases,
		count:   t.count,
	}
}

func (t *grokSearchCounter) restore(snap grokSearchCounterSnapshot) {
	if t == nil {
		return
	}
	if t.aliases == nil {
		t.aliases = make(map[string]*grokSearchCall, len(snap.aliases))
	} else {
		clear(t.aliases)
	}
	roots := make(map[*grokSearchCall]*grokSearchCall, len(snap.aliases))
	for key, call := range snap.aliases {
		if call == nil {
			continue
		}
		r := call.root()
		cloned := roots[r]
		if cloned == nil {
			cloned = &grokSearchCall{}
			roots[r] = cloned
		}
		t.aliases[key] = cloned
	}
	t.count = snap.count
}

func (t *grokSearchCounter) observeItem(item gjson.Result, index string) {
	if item.Get("execution").String() == "client" {
		return
	}
	switch item.Get("status").String() {
	case "", "completed":
	default:
		return
	}
	switch item.Get("type").String() {
	case "web_search_call", "x_search_call", "tool_search_call":
	case "function_call", "custom_tool_call":
		name := strings.ToLower(strings.TrimSpace(item.Get("name").String()))
		if t.clientTools[name] || (name != "x_search" && name != "web_search" && name != "tool_search") {
			return
		}
	default:
		return
	}
	keys := make([]string, 0, 3)
	for _, field := range []string{"id", "call_id"} {
		if id := item.Get(field).String(); id != "" {
			keys = append(keys, "id:"+id)
		}
	}
	if index != "" {
		keys = append(keys, "index:"+index)
	}
	// A fragment with neither ID nor output_index cannot be distinguished
	// from a repeated completion. Its terminal output position can count it.
	if len(keys) == 0 {
		return
	}
	var call *grokSearchCall
	for _, key := range keys {
		if previous := t.aliases[key]; previous != nil {
			root := previous.root()
			if call == nil {
				call = root
			} else if root != call {
				root.parent = call
				t.count--
			}
		}
	}
	if call == nil {
		call = &grokSearchCall{}
		t.count++
	}
	for _, key := range keys {
		t.aliases[key] = call
	}
}

func (t *grokSearchCounter) observeOutput(envelope gjson.Result) {
	response := envelope.Get("response")
	if status := firstNonEmpty(response.Get("status").String(), envelope.Get("status").String()); status != "" && status != "completed" {
		return
	}
	// The nested response is authoritative when it has an output array.
	output := response.Get("output")
	if !output.IsArray() {
		output = envelope.Get("output")
	}
	for index, item := range output.Array() {
		t.observeItem(item, strconv.Itoa(index))
	}
}

func (t *grokSearchCounter) observeEvent(data, eventType string) {
	if t == nil {
		return
	}
	switch eventType {
	case "response.output_item.done":
		if !gjson.Valid(data) {
			return
		}
		payload := gjson.Parse(data)
		index := payload.Get("output_index")
		position := ""
		if index.Type == gjson.Number && index.Int() >= 0 {
			position = strconv.FormatInt(index.Int(), 10)
		}
		t.observeItem(payload.Get("item"), position)
	case "response.completed", "response.done":
		if !gjson.Valid(data) {
			return
		}
		t.observeOutput(gjson.Parse(data))
	}
}

func (t *grokSearchCounter) observeSSE(body string) {
	if t == nil {
		return
	}
	pending := ""
	for line := range strings.SplitSeq(body, "\n") {
		if strings.TrimSpace(line) == "" {
			pending = ""
			continue
		}
		if event, ok := extractOpenAISSEEventLine(line); ok {
			pending = event
		}
		if data, ok := extractOpenAISSEDataLine(line); ok {
			t.observeEvent(data, firstNonEmpty(gjson.Get(data, "type").String(), pending))
		}
	}
}
