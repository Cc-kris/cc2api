package service

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unsafe"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// openAIRequestView keeps the original Responses request bytes while queuing
// simple field edits. Complex transformations can still request the decoded
// map, but independent scalar edits are applied to the raw body in one pass.
type openAIRequestView struct {
	body               []byte
	Model              string
	Stream             bool
	PromptCacheKey     string
	PreviousResponseID string
	ServiceTier        string
	ReasoningEffort    string
	patches            []openAIRequestPatch
	patchesDisabled    bool
}

type openAIRequestPatch struct {
	path   string
	delete bool
	value  any
}

func newOpenAIRequestView(body []byte) openAIRequestView {
	if len(body) == 0 {
		return openAIRequestView{}
	}
	view := openAIRequestView{body: body}
	object := bytes.TrimLeft(body, " \n\r\t")
	if len(object) == 0 {
		return view
	}
	if object[0] != '{' {
		return readLegacyOpenAIRequestView(body)
	}

	const (
		modelField uint8 = 1 << iota
		streamField
		promptCacheKeyField
		previousResponseIDField
		serviceTierField
		reasoningField
		allFields = modelField | streamField | promptCacheKeyField | previousResponseIDField | serviceTierField | reasoningField
	)
	// Borrow the immutable request buffer only for this iteration. The result
	// retains no string aliases to it, so later in-place patches are safe.
	raw := unsafe.String(unsafe.SliceData(object), len(object))
	root := gjson.Result{Type: gjson.JSON, Raw: raw}
	var seen uint8
	cursor := 1
	first := true
	irregular := false
	root.ForEach(func(key, value gjson.Result) bool {
		// ForEach is lenient. On irregular syntax, preserve the old field
		// lookup behavior instead of relying on a different recovery algorithm.
		keyEnd := key.Index + len(key.Raw)
		valueEnd := value.Index + len(value.Raw)
		if key.Index < cursor || keyEnd > value.Index || valueEnd > len(raw) {
			irregular = true
			return false
		}
		separator := strings.TrimSpace(raw[cursor:key.Index])
		if (first && separator != "") || (!first && separator != ",") ||
			strings.TrimSpace(raw[keyEnd:value.Index]) != ":" {
			irregular = true
			return false
		}
		first = false
		cursor = valueEnd
		var field uint8
		switch key.Str {
		case "model":
			field = modelField
		case "stream":
			field = streamField
		case "prompt_cache_key":
			field = promptCacheKeyField
		case "previous_response_id":
			field = previousResponseIDField
		case "service_tier":
			field = serviceTierField
		case "reasoning":
			field = reasoningField
		}
		if field == 0 || seen&field != 0 {
			return true
		}
		switch field {
		case modelField:
			view.Model = strings.Clone(strings.TrimSpace(value.String()))
		case streamField:
			view.Stream = value.Bool()
		case promptCacheKeyField:
			view.PromptCacheKey = strings.Clone(strings.TrimSpace(value.String()))
		case previousResponseIDField:
			view.PreviousResponseID = strings.Clone(strings.TrimSpace(value.String()))
		case serviceTierField:
			view.ServiceTier = strings.Clone(strings.TrimSpace(value.String()))
		case reasoningField:
			effort := value.Get("effort")
			if !effort.Exists() {
				// A duplicate parent can provide the first matching nested path.
				return true
			}
			view.ReasoningEffort = strings.Clone(strings.TrimSpace(effort.String()))
		}
		seen |= field
		return seen != allFields
	})
	if irregular || (seen != allFields && !strings.HasPrefix(strings.TrimLeft(raw[cursor:], " \n\r\t"), "}")) {
		return readLegacyOpenAIRequestView(body)
	}
	return view
}

func readLegacyOpenAIRequestView(body []byte) openAIRequestView {
	return openAIRequestView{
		body:               body,
		Model:              strings.TrimSpace(gjson.GetBytes(body, "model").String()),
		Stream:             gjson.GetBytes(body, "stream").Bool(),
		PromptCacheKey:     strings.TrimSpace(gjson.GetBytes(body, "prompt_cache_key").String()),
		PreviousResponseID: strings.TrimSpace(gjson.GetBytes(body, "previous_response_id").String()),
		ServiceTier:        strings.TrimSpace(gjson.GetBytes(body, "service_tier").String()),
		ReasoningEffort:    strings.TrimSpace(gjson.GetBytes(body, "reasoning.effort").String()),
	}
}

func (v openAIRequestView) Decode(c *gin.Context) (map[string]any, error) {
	var reqBody map[string]any
	decoder := json.NewDecoder(bytes.NewReader(v.body))
	decoder.UseNumber()
	if err := decoder.Decode(&reqBody); err != nil {
		return nil, fmt.Errorf("parse request: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			err = errors.New("multiple JSON values")
		}
		return nil, fmt.Errorf("parse request trailing data: %w", err)
	}
	if c != nil {
		c.Set(OpenAIParsedRequestBodyKey, reqBody)
	}
	return reqBody, nil
}

func (v *openAIRequestView) MarkPatchSet(path string, value any) {
	if v == nil || v.patchesDisabled {
		return
	}
	path = strings.TrimSpace(path)
	if path == "" {
		v.DisablePatches()
		return
	}
	v.patches = append(v.patches, openAIRequestPatch{path: path, value: value})
}

func (v *openAIRequestView) MarkPatchDelete(path string) {
	if v == nil || v.patchesDisabled {
		return
	}
	path = strings.TrimSpace(path)
	if path == "" {
		v.DisablePatches()
		return
	}
	v.patches = append(v.patches, openAIRequestPatch{path: path, delete: true})
}

func (v *openAIRequestView) DisablePatches() {
	if v == nil {
		return
	}
	v.patchesDisabled = true
	v.patches = nil
}

func (v openAIRequestView) HasPatches() bool {
	return !v.patchesDisabled && len(v.patches) > 0
}

func (v openAIRequestView) ApplyPatches() ([]byte, error) {
	if v.patchesDisabled || len(v.patches) == 0 {
		return nil, errors.New("openai request patches disabled")
	}
	body := v.body
	for _, patch := range v.patches {
		var err error
		if patch.delete {
			body, err = sjson.DeleteBytes(body, patch.path)
		} else {
			body, err = sjson.SetBytes(body, patch.path, patch.value)
		}
		if err != nil {
			return nil, err
		}
	}
	return body, nil
}
