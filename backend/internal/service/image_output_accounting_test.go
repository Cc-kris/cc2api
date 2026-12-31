package service

import (
	"slices"
	"testing"
)

func TestOpenAIImageOutputCounter_TextOnlyMessage(t *testing.T) {
	// Simulate a text-only response from /v1/responses
	// The response.output_item.done event for a text message
	sseBody := `data: {"type":"response.created","response":{"id":"resp_123"}}

data: {"type":"response.in_progress","response":{"id":"resp_123"}}

data: {"type":"response.output_item.added","item":{"id":"item_1","type":"message","role":"assistant","status":"in_progress"}}

data: {"type":"response.output_text.delta","item_id":"item_1","output_index":0,"content_index":0,"delta":"Hello"}

data: {"type":"response.output_text.done","item_id":"item_1","output_index":0,"content_index":0,"text":"Hello"}

data: {"type":"response.output_item.done","item":{"id":"item_1","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"Hello"}]}}

data: {"type":"response.completed","response":{"id":"resp_123","output":[{"id":"item_1","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"Hello"}]}],"usage":{"input_tokens":10,"output_tokens":5}}}

data: [DONE]`

	count := countOpenAIImageOutputsFromSSEBody(sseBody)
	if count != 0 {
		t.Errorf("expected 0 images for text-only message, got %d", count)
	}
}

func TestOpenAIImageOutputCounter_NestedSub2API_StandardResponse(t *testing.T) {
	// Simulate what a nested sub2api setup receives
	// When the upstream sub2api returns a standard response, the downstream
	// sub2api receives SSE events. This test verifies that no false positives
	// occur.
	sseBody := `data: {"type":"response.created","response":{"id":"resp_nested_1","object":"response","status":"in_progress"}}

data: {"type":"response.in_progress","response":{"id":"resp_nested_1","object":"response","status":"in_progress"}}

data: {"type":"response.output_item.added","item":{"id":"item_nested_1","type":"message","role":"assistant","status":"in_progress"}}

data: {"type":"response.output_text.delta","item_id":"item_nested_1","output_index":0,"content_index":0,"delta":"你好"}

data: {"type":"response.output_text.done","item_id":"item_nested_1","output_index":0,"content_index":0,"text":"你好！有什么我可以帮助你的吗？"}

data: {"type":"response.output_item.done","item":{"id":"item_nested_1","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"你好！有什么我可以帮助你的吗？"}]}}

data: {"type":"response.completed","response":{"id":"resp_nested_1","object":"response","status":"completed","output":[{"id":"item_nested_1","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"你好！有什么我可以帮助你的吗？"}]}],"usage":{"input_tokens":15,"output_tokens":12}}}

data: [DONE]`

	count := countOpenAIImageOutputsFromSSEBody(sseBody)
	if count != 0 {
		t.Errorf("expected 0 images for nested sub2api text-only response, got %d", count)
	}
}

func TestOpenAIImageOutputCounter_JSONResponse_TextOnly(t *testing.T) {
	// Simulate JSON response (non-streaming) for text-only message
	jsonBody := `{
		"id": "resp_json_1",
		"object": "response",
		"status": "completed",
		"output": [
			{
				"id": "item_json_1",
				"type": "message",
				"role": "assistant",
				"status": "completed",
				"content": [
					{
						"type": "output_text",
						"text": "Hello!"
					}
				]
			}
		],
		"usage": {
			"input_tokens": 10,
			"output_tokens": 5
		}
	}`

	count := countOpenAIResponseImageOutputsFromJSONBytes([]byte(jsonBody))
	if count != 0 {
		t.Errorf("expected 0 images for text-only JSON response, got %d", count)
	}
}

func TestOpenAIImageOutputCounter_DataArray_FalsePositive(t *testing.T) {
	// Test: SSE events in /v1/responses should NOT have a "data" array field,
	// but if one is present with actual image URLs, it should be counted.
	// The bug was that addDataArray counted ALL array elements without checking
	// if they contained actual image output (url/b64_json).
	//
	// Test 1: data array with non-image objects should NOT count
	sseWithNonImageData := `data: {"type":"response.completed","response":{"id":"resp_1","output":[{"id":"item_1","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"Hello"}]}]},"data":[{"id":"not_an_image","status":"done"}]}

data: [DONE]`

	count := countOpenAIImageOutputsFromSSEBody(sseWithNonImageData)
	if count != 0 {
		t.Errorf("expected 0 images for data array without image output, got %d", count)
	}

	// Test 2: data array with actual image output should still count correctly
	sseWithImageData := `data: {"type":"response.completed","response":{"id":"resp_1","output":[]},"data":[{"url":"https://example.com/img.png"}]}

data: [DONE]`

	count2 := countOpenAIImageOutputsFromSSEBody(sseWithImageData)
	if count2 != 1 {
		t.Errorf("expected 1 image for data array with image URL, got %d", count2)
	}
}

func TestOpenAIImageOutputCounter_JSONResponse_DataArray_FalsePositive(t *testing.T) {
	// Test: JSON responses in /v1/responses should NOT have a "data" array field.
	// But if one is present with non-image objects, it should NOT cause false counting.
	jsonWithNonImageData := `{
		"id": "resp_1",
		"object": "response",
		"status": "completed",
		"output": [
			{
				"id": "item_1",
				"type": "message",
				"role": "assistant",
				"status": "completed",
				"content": [{"type": "output_text", "text": "Hello"}]
			}
		],
		"data": [
			{"id": "not_an_image", "status": "done"}
		],
		"usage": {"input_tokens": 10, "output_tokens": 5}
	}`

	count := countOpenAIResponseImageOutputsFromJSONBytes([]byte(jsonWithNonImageData))
	if count != 0 {
		t.Errorf("expected 0 images for data array without image output, got %d", count)
	}

	// Test: data array with actual image output should still count correctly
	jsonWithImageData := `{
		"id": "resp_1",
		"object": "response",
		"output": [],
		"data": [
			{"url": "https://example.com/img.png"}
		]
	}`

	count2 := countOpenAIResponseImageOutputsFromJSONBytes([]byte(jsonWithImageData))
	if count2 != 1 {
		t.Errorf("expected 1 image for data array with image URL, got %d", count2)
	}
}

func TestOpenAIImageOutputCounter_PassthroughSSEToJSON_Conversion(t *testing.T) {
	// Simulate the scenario in handlePassthroughSSEToJSON where extractCodexFinalResponse
	// successfully extracts the response JSON, then countOpenAIResponseImageOutputsFromJSONBytes
	// is called on the extracted response object.
	//
	// The extracted response is just the "response" field from the "response.done" event.
	// This should NOT have a "data" array.
	extractedResponse := `{
		"id": "resp_extracted_1",
		"object": "response",
		"status": "completed",
		"output": [
			{
				"id": "item_ext_1",
				"type": "message",
				"role": "assistant",
				"status": "completed",
				"content": [{"type": "output_text", "text": "Hello"}]
			}
		],
		"usage": {"input_tokens": 10, "output_tokens": 5}
	}`

	count := countOpenAIResponseImageOutputsFromJSONBytes([]byte(extractedResponse))
	if count != 0 {
		t.Errorf("expected 0 images for extracted response JSON, got %d", count)
	}
}

func TestOpenAIImageOutputCounter_AddDataArray_FromVariousSources(t *testing.T) {
	// Test various JSON payloads that might trigger addDataArray or addImageOutputItem
	tests := []struct {
		name     string
		json     string
		expected int
	}{
		{
			name:     "standard response.done event",
			json:     `{"type":"response.done","response":{"id":"r1","output":[{"type":"message","id":"m1","content":[{"type":"output_text","text":"hi"}]}]}}`,
			expected: 0,
		},
		{
			name:     "response with null data field",
			json:     `{"type":"response.done","response":{"id":"r1","output":[]},"data":null}`,
			expected: 0,
		},
		{
			name:     "response with empty data array",
			json:     `{"type":"response.done","response":{"id":"r1","output":[]},"data":[]}`,
			expected: 0,
		},
		{
			name:     "response with single-element data array",
			json:     `{"type":"response.done","response":{"id":"r1","output":[]},"data":[{"url":"https://example.com/img.png"}]}`,
			expected: 1,
		},
		{
			name:     "image_generation.completed event without result",
			json:     `{"type":"image_generation.completed","item":{"type":"image_generation.completed","id":"call_1"}}`,
			expected: 0,
		},
		{
			name:     "output_item with empty type",
			json:     `{"type":"response.output_item.done","item":{"id":"x1","status":"completed"}}`,
			expected: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			counter := newOpenAIImageOutputCounter()
			counter.AddSSEData([]byte(tt.json))
			count := counter.Count()
			if count != tt.expected {
				t.Errorf("expected count=%d, got %d (maxDataCount=%d, count=%d)", tt.expected, count, counter.maxDataCount, counter.count)
			}
		})
	}
}

func TestOpenAIImageOutputCounter_AddJSONResponse_Exported(t *testing.T) {
	tests := []struct {
		name     string
		json     string
		expected int
	}{
		{
			name:     "standard /v1/responses JSON response",
			json:     `{"id":"r1","object":"response","output":[{"type":"message","id":"m1","content":[{"type":"output_text","text":"hi"}]}],"usage":{"input_tokens":10,"output_tokens":5}}`,
			expected: 0,
		},
		{
			name:     "response with data field (like /v1/images/generations)",
			json:     `{"id":"r1","object":"response","output":[{"type":"message","id":"m1","content":[{"type":"output_text","text":"hi"}]}],"data":[{"url":"https://example.com/img.png"}],"usage":{"input_tokens":10,"output_tokens":5}}`,
			expected: 1,
		},
		{
			name:     "response with empty data array",
			json:     `{"id":"r1","object":"response","output":[],"data":[]}`,
			expected: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			count := countOpenAIResponseImageOutputsFromJSONBytes([]byte(tt.json))
			if count != tt.expected {
				t.Errorf("expected count=%d, got %d", tt.expected, count)
			}
		})
	}
}

func TestOpenAIImageOutputCounter_DataArray_ScalarsAndNonImageObjects(t *testing.T) {
	t.Run("scalars and non-image objects yield zero count and nil sizes", func(t *testing.T) {
		jsonBody := []byte(`{
			"id": "resp_scalar",
			"data": [
				"not-an-object",
				123,
				true,
				null,
				["nested"],
				{"id": "meta_1", "size": "1024x1024"},
				{"url": "   ", "b64_json": "\t\n", "size": "512x512"}
			]
		}`)

		if got := countOpenAIResponseImageOutputsFromJSONBytes(jsonBody); got != 0 {
			t.Errorf("JSON count: expected 0, got %d", got)
		}
		if got := collectOpenAIResponseImageOutputSizesFromJSONBytes(jsonBody); len(got) != 0 {
			t.Errorf("JSON sizes: expected empty, got %v", got)
		}

		sseBody := "data: " + string(jsonBody) + "\n\ndata: [DONE]\n\n"
		if got := countOpenAIImageOutputsFromSSEBody(sseBody); got != 0 {
			t.Errorf("SSE count: expected 0, got %d", got)
		}
		if got := collectOpenAIImageOutputSizesFromSSEBody(sseBody); len(got) != 0 {
			t.Errorf("SSE sizes: expected empty, got %v", got)
		}
	})

	t.Run("mixed data array counts only real image objects and their sizes", func(t *testing.T) {
		jsonBody := []byte(`{
			"data": [
				"scalar",
				42,
				{"id": "non_image", "size": "256x256"},
				{"url": "https://example.com/a.png", "size": "1024x1024"},
				{"b64_json": "ZmFrZS1pbWFnZS1i", "size": "1536x1024"},
				{"url": "   ", "size": "512x512"}
			]
		}`)

		if got := countOpenAIResponseImageOutputsFromJSONBytes(jsonBody); got != 2 {
			t.Errorf("expected 2 real images, got %d", got)
		}
		wantSizes := []string{"1024x1024", "1536x1024"}
		if got := collectOpenAIResponseImageOutputSizesFromJSONBytes(jsonBody); !slices.Equal(got, wantSizes) {
			t.Errorf("expected sizes %v, got %v", wantSizes, got)
		}
	})
}

func TestOpenAIImageOutputCounter_CompletedEventsWithoutPayload(t *testing.T) {
	payloadlessEvents := []struct {
		name string
		data string
	}{
		{
			name: "image_generation.completed item with only type/id/call_id",
			data: `{"type":"image_generation.completed","item":{"type":"image_generation.completed","id":"ig_1","call_id":"call_1"}}`,
		},
		{
			name: "image_generation.completed output with only type/id/call_id",
			data: `{"type":"image_generation.completed","output":{"type":"image_generation.completed","id":"ig_2","call_id":"call_2"}}`,
		},
		{
			name: "image_generation.completed root with only type/id/call_id",
			data: `{"type":"image_generation.completed","id":"ig_3","call_id":"call_3"}`,
		},
		{
			name: "image_generation.completed whitespace-only payload fields",
			data: `{"type":"image_generation.completed","id":"ig_4","result":"   ","b64_json":"","url":" \t\n "}`,
		},
		{
			name: "image_edit.completed without payload",
			data: `{"type":"image_edit.completed","id":"ie_1","call_id":"call_4"}`,
		},
		{
			name: "response.output_item.done image_generation_call without payload",
			data: `{"type":"response.output_item.done","item":{"type":"image_generation_call","id":"ig_5","call_id":"call_5","status":"completed"}}`,
		},
		{
			name: "response.completed output image_generation.completed without payload",
			data: `{"type":"response.completed","response":{"output":[{"type":"image_generation.completed","id":"ig_6","call_id":"call_6"}]}}`,
		},
	}

	for _, tt := range payloadlessEvents {
		t.Run(tt.name, func(t *testing.T) {
			counter := newOpenAIImageOutputCounter()
			counter.AddSSEData([]byte(tt.data))
			if got := counter.Count(); got != 0 {
				t.Errorf("expected 0 images for payloadless event, got %d", got)
			}
			if got := counter.Sizes(); len(got) != 0 {
				t.Errorf("expected no sizes for payloadless event, got %v", got)
			}
		})
	}

	t.Run("non-streaming JSON image_generation.completed without payload", func(t *testing.T) {
		body := []byte(`{"id":"resp_1","output":[{"type":"image_generation.completed","id":"ig_7","call_id":"call_7","size":"1024x1024"}]}`)
		if got := countOpenAIResponseImageOutputsFromJSONBytes(body); got != 0 {
			t.Errorf("expected 0 images, got %d", got)
		}
		if got := collectOpenAIResponseImageOutputSizesFromJSONBytes(body); len(got) != 0 {
			t.Errorf("expected empty sizes, got %v", got)
		}
	})

	t.Run("completed events with real payload still count", func(t *testing.T) {
		counter := newOpenAIImageOutputCounter()
		counter.AddSSEData([]byte(`{"type":"image_generation.completed","id":"ig_ok","b64_json":"ZmFrZS0x","size":"1024x1024"}`))
		counter.AddSSEData([]byte(`{"type":"image_edit.completed","id":"ie_ok","url":"https://example.com/edit.png","size":"1536x1024"}`))
		if got := counter.Count(); got != 2 {
			t.Errorf("expected 2 images, got %d", got)
		}
		wantSizes := []string{"1024x1024", "1536x1024"}
		if got := counter.Sizes(); !slices.Equal(got, wantSizes) {
			t.Errorf("expected sizes %v, got %v", wantSizes, got)
		}
	})
}

func TestOpenAIImageOutputCounter_PartialImageExcludedAndDeduplication(t *testing.T) {
	counter := newOpenAIImageOutputCounter()

	// Partial image frames must be ignored.
	counter.AddSSEData([]byte(`{"type":"response.image_generation_call.partial_image","partial_image_b64":"partial-1"}`))
	counter.AddSSEData([]byte(`{"type":"response.output_item.done","item":{"id":"ig_partial","type":"image_generation_call","partial_image_index":0,"result":"partial-2","size":"512x512"}}`))

	// Dedup by id + backfill size when later frame supplies it.
	counter.AddSSEData([]byte(`{"type":"response.output_item.done","item":{"id":"ig_1","call_id":"call_1","type":"image_generation_call","result":"img-a"}}`))
	counter.AddSSEData([]byte(`{"type":"response.completed","response":{"output":[{"id":"ig_1","call_id":"call_other","type":"image_generation_call","result":"img-a","size":"1024x1024"}]}}`))

	// Dedup by call_id when id is absent.
	counter.AddSSEData([]byte(`{"type":"response.output_item.done","item":{"call_id":"call_2","type":"image_generation_call","b64_json":"img-b","size":"1536x1024"}}`))
	counter.AddSSEData([]byte(`{"type":"response.completed","response":{"output":[{"call_id":"call_2","type":"image_generation_call","b64_json":"img-b"}]}}`))

	// Dedup by SHA-256(result) when both id and call_id are absent.
	counter.AddSSEData([]byte(`{"type":"image_generation.completed","url":"https://example.com/same.png","size":"1024x1536"}`))
	counter.AddSSEData([]byte(`{"type":"image_generation.completed","url":"https://example.com/same.png"}`))
	counter.AddSSEData([]byte(`{"type":"image_generation.completed","url":"https://example.com/distinct.png","size":"2048x2048"}`))

	if got := counter.Count(); got != 4 {
		t.Errorf("expected 4 deduplicated final images, got %d", got)
	}
	wantSizes := []string{"1024x1024", "1536x1024", "1024x1536", "2048x2048"}
	if got := counter.Sizes(); !slices.Equal(got, wantSizes) {
		t.Errorf("expected sizes %v, got %v", wantSizes, got)
	}
}

func TestOpenAIImageOutputCounter_ProtocolConsistency_JSON_SSE_WS(t *testing.T) {
	t.Run("non-image responses consistently report zero across JSON, SSE, and WS", func(t *testing.T) {
		jsonPayload := []byte(`{
			"id": "resp_text",
			"object": "response",
			"status": "completed",
			"output": [
				{"id": "msg_1", "type": "message", "content": [{"type": "output_text", "text": "hello"}]},
				{"id": "ig_empty", "call_id": "call_empty", "type": "image_generation.completed"}
			],
			"data": ["scalar", {"id": "not_image", "size": "1024x1024"}]
		}`)

		wsFrames := [][]byte{
			[]byte(`{"type":"response.created","response":{"id":"resp_text"}}`),
			[]byte(`{"type":"response.output_item.done","item":{"id":"msg_1","type":"message","content":[{"type":"output_text","text":"hello"}]}}`),
			[]byte(`{"type":"image_generation.completed","id":"ig_empty","call_id":"call_empty"}`),
			[]byte(`{"type":"response.completed","response":{"id":"resp_text","output":[{"id":"msg_1","type":"message","content":[{"type":"output_text","text":"hello"}]},{"id":"ig_empty","call_id":"call_empty","type":"image_generation.completed"}]},"data":["scalar",{"id":"not_image","size":"1024x1024"}]}`),
		}

		var sseBuilder string
		wsCounter := newOpenAIImageOutputCounter()
		for _, frame := range wsFrames {
			wsCounter.AddSSEData(frame)
			sseBuilder += "data: " + string(frame) + "\n\n"
		}
		sseBuilder += "data: [DONE]\n\n"

		jsonCount := countOpenAIResponseImageOutputsFromJSONBytes(jsonPayload)
		sseCount := countOpenAIImageOutputsFromSSEBody(sseBuilder)
		wsCount := wsCounter.Count()
		if jsonCount != 0 || sseCount != 0 || wsCount != 0 {
			t.Errorf("expected zero counts across protocols, got json=%d sse=%d ws=%d", jsonCount, sseCount, wsCount)
		}

		jsonSizes := collectOpenAIResponseImageOutputSizesFromJSONBytes(jsonPayload)
		sseSizes := collectOpenAIImageOutputSizesFromSSEBody(sseBuilder)
		wsSizes := wsCounter.Sizes()
		if len(jsonSizes) != 0 || len(sseSizes) != 0 || len(wsSizes) != 0 {
			t.Errorf("expected empty sizes across protocols, got json=%v sse=%v ws=%v", jsonSizes, sseSizes, wsSizes)
		}
	})

	t.Run("real multi-image responses match count and sizes across JSON, SSE, and WS", func(t *testing.T) {
		jsonPayload := []byte(`{
			"id": "resp_img",
			"object": "response",
			"status": "completed",
			"output": [
				{"id": "ig_1", "type": "image_generation_call", "result": "base64-a", "size": "1024x1024"},
				{"id": "ig_2", "type": "image_generation_call", "url": "https://example.com/b.png", "size": "1536x1024"}
			]
		}`)

		wsFrames := [][]byte{
			[]byte(`{"type":"response.created","response":{"id":"resp_img"}}`),
			[]byte(`{"type":"response.image_generation_call.partial_image","partial_image_b64":"preview"}`),
			[]byte(`{"type":"response.output_item.done","item":{"id":"ig_1","type":"image_generation_call","result":"base64-a","size":"1024x1024"}}`),
			[]byte(`{"type":"response.output_item.done","item":{"id":"ig_2","type":"image_generation_call","url":"https://example.com/b.png","size":"1536x1024"}}`),
			[]byte(`{"type":"response.completed","response":{"id":"resp_img","output":[{"id":"ig_1","type":"image_generation_call","result":"base64-a","size":"1024x1024"},{"id":"ig_2","type":"image_generation_call","url":"https://example.com/b.png","size":"1536x1024"}]}}`),
		}

		var sseBuilder string
		wsCounter := newOpenAIImageOutputCounter()
		for _, frame := range wsFrames {
			wsCounter.AddSSEData(frame)
			sseBuilder += "data: " + string(frame) + "\n\n"
		}
		sseBuilder += "data: [DONE]\n\n"

		wantCount := 2
		wantSizes := []string{"1024x1024", "1536x1024"}

		jsonCount := countOpenAIResponseImageOutputsFromJSONBytes(jsonPayload)
		sseCount := countOpenAIImageOutputsFromSSEBody(sseBuilder)
		wsCount := wsCounter.Count()
		if jsonCount != wantCount || sseCount != wantCount || wsCount != wantCount {
			t.Errorf("expected count=%d across protocols, got json=%d sse=%d ws=%d", wantCount, jsonCount, sseCount, wsCount)
		}

		jsonSizes := collectOpenAIResponseImageOutputSizesFromJSONBytes(jsonPayload)
		sseSizes := collectOpenAIImageOutputSizesFromSSEBody(sseBuilder)
		wsSizes := wsCounter.Sizes()
		if !slices.Equal(jsonSizes, wantSizes) || !slices.Equal(sseSizes, wantSizes) || !slices.Equal(wsSizes, wantSizes) {
			t.Errorf("expected sizes=%v across protocols, got json=%v sse=%v ws=%v", wantSizes, jsonSizes, sseSizes, wsSizes)
		}
	})
}

func TestOpenAIImageOutputCounter_NonStringFieldsRejected(t *testing.T) {
	t.Run("data array ignores non-string url and b64_json fields", func(t *testing.T) {
		payload := []byte(`{
			"id": "resp_non_string_data",
			"data": [
				{"url": 123, "size": "1024x1024"},
				{"url": true, "size": "1024x1024"},
				{"url": false},
				{"url": {}},
				{"url": []},
				{"url": null},
				{"b64_json": 456, "size": "512x512"},
				{"b64_json": true},
				{"b64_json": false},
				{"b64_json": {}},
				{"b64_json": []},
				{"b64_json": null}
			]
		}`)

		if got := countOpenAIResponseImageOutputsFromJSONBytes(payload); got != 0 {
			t.Errorf("JSON count: expected 0, got %d", got)
		}
		if got := collectOpenAIResponseImageOutputSizesFromJSONBytes(payload); len(got) != 0 {
			t.Errorf("JSON sizes: expected empty, got %v", got)
		}

		sseBody := "data: " + string(payload) + "\n\ndata: [DONE]\n\n"
		if got := countOpenAIImageOutputsFromSSEBody(sseBody); got != 0 {
			t.Errorf("SSE count: expected 0, got %d", got)
		}
		if got := collectOpenAIImageOutputSizesFromSSEBody(sseBody); len(got) != 0 {
			t.Errorf("SSE sizes: expected empty, got %v", got)
		}
	})

	t.Run("output and completed events ignore non-string result, b64_json, url, and type", func(t *testing.T) {
		cases := []struct {
			name string
			data string
		}{
			{
				name: "image_generation.completed result empty array",
				data: `{"type":"image_generation.completed","id":"ig_1","result":[]}`,
			},
			{
				name: "image_generation.completed result empty object",
				data: `{"type":"image_generation.completed","id":"ig_2","result":{}}`,
			},
			{
				name: "image_generation.completed result boolean true",
				data: `{"type":"image_generation.completed","id":"ig_3","result":true}`,
			},
			{
				name: "image_generation.completed b64_json number",
				data: `{"type":"image_generation.completed","id":"ig_4","b64_json":123}`,
			},
			{
				name: "image_generation.completed url boolean false",
				data: `{"type":"image_generation.completed","id":"ig_5","url":false}`,
			},
			{
				name: "image_edit.completed nested item non-string payloads",
				data: `{"type":"image_edit.completed","item":{"type":"image_edit.completed","id":"ie_1","result":{},"b64_json":[],"url":123}}`,
			},
			{
				name: "response.output_item.done non-string result",
				data: `{"type":"response.output_item.done","item":{"type":"image_generation_call","id":"ig_6","result":{},"b64_json":false,"url":[]}}`,
			},
			{
				name: "response.output_item.done non-string type rejected even with string result",
				data: `{"type":"response.output_item.done","item":{"type":123,"id":"ig_7","result":"ZmFrZQ=="}}`,
			},
			{
				name: "response.output_item.done explicit null type rejected even with string result",
				data: `{"type":"response.output_item.done","item":{"type":null,"id":"ig_null_type","result":"ZmFrZQ=="}}`,
			},
			{
				name: "response.output_item.done explicit empty type rejected even with string result",
				data: `{"type":"response.output_item.done","item":{"type":"","id":"ig_empty_type","result":"ZmFrZQ=="}}`,
			},
			{
				name: "response.output_item.done explicit whitespace type rejected even with string result",
				data: `{"type":"response.output_item.done","item":{"type":"   ","id":"ig_ws_type","result":"ZmFrZQ=="}}`,
			},
			{
				name: "response.completed output non-string payloads",
				data: `{"type":"response.completed","response":{"output":[{"type":"image_generation_call","id":"ig_8","result":123},{"type":"image_generation.completed","id":"ig_9","b64_json":{},"url":true},{"type":{},"id":"ig_10","url":"https://example.com/a.png"},{"type":null,"id":"ig_11","result":"ZmFrZQ=="},{"type":"","id":"ig_12","url":"https://example.com/b.png"}]}}`,
			},
		}

		for _, tt := range cases {
			t.Run(tt.name, func(t *testing.T) {
				counter := newOpenAIImageOutputCounter()
				counter.AddSSEData([]byte(tt.data))
				if got := counter.Count(); got != 0 {
					t.Errorf("SSE/WS count: expected 0, got %d", got)
				}
				if got := counter.Sizes(); len(got) != 0 {
					t.Errorf("SSE/WS sizes: expected empty, got %v", got)
				}
			})
		}

		jsonPayload := []byte(`{
			"id": "resp_non_string_output",
			"output": [
				{"type": "image_generation_call", "id": "ig_1", "result": {}, "size": "1024x1024"},
				{"type": "image_generation.completed", "id": "ig_2", "result": [], "b64_json": true, "url": 123},
				{"type": 999, "id": "ig_3", "result": "real-b64"},
				{"type": null, "id": "ig_4", "result": "real-b64"},
				{"type": "", "id": "ig_5", "result": "real-b64"}
			]
		}`)
		if got := countOpenAIResponseImageOutputsFromJSONBytes(jsonPayload); got != 0 {
			t.Errorf("JSON output count: expected 0, got %d", got)
		}
		if got := collectOpenAIResponseImageOutputSizesFromJSONBytes(jsonPayload); len(got) != 0 {
			t.Errorf("JSON output sizes: expected empty, got %v", got)
		}
	})

	t.Run("non-string size never pollutes Sizes on real images", func(t *testing.T) {
		dataPayload := []byte(`{
			"data": [
				{"url": "https://example.com/1.png", "size": {}},
				{"b64_json": "ZmFrZS0y", "size": []},
				{"url": "https://example.com/3.png", "size": 1024},
				{"b64_json": "ZmFrZS00", "size": true},
				{"url": "https://example.com/5.png", "size": "1024x1024"}
			]
		}`)
		if got := countOpenAIResponseImageOutputsFromJSONBytes(dataPayload); got != 5 {
			t.Errorf("data count: expected 5, got %d", got)
		}
		wantDataSizes := []string{"1024x1024"}
		if got := collectOpenAIResponseImageOutputSizesFromJSONBytes(dataPayload); !slices.Equal(got, wantDataSizes) {
			t.Errorf("data sizes: expected %v, got %v", wantDataSizes, got)
		}

		outputPayload := []byte(`{
			"output": [
				{"id": "ig_1", "type": "image_generation_call", "result": "img-1", "size": {}},
				{"id": "ig_2", "type": "image_generation_call", "result": "img-2", "size": 2048},
				{"id": "ig_3", "type": "image_generation_call", "result": "img-3", "size": false},
				{"id": "ig_4", "type": "image_generation_call", "result": "img-4", "size": "1536x1024"}
			]
		}`)
		if got := countOpenAIResponseImageOutputsFromJSONBytes(outputPayload); got != 4 {
			t.Errorf("output count: expected 4, got %d", got)
		}
		wantOutputSizes := []string{"1536x1024"}
		if got := collectOpenAIResponseImageOutputSizesFromJSONBytes(outputPayload); !slices.Equal(got, wantOutputSizes) {
			t.Errorf("output sizes: expected %v, got %v", wantOutputSizes, got)
		}
	})

	t.Run("non-string id and call_id fall back to content hash deduplication", func(t *testing.T) {
		counter := newOpenAIImageOutputCounter()
		counter.AddSSEData([]byte(`{"type":"response.output_item.done","item":{"id":false,"call_id":123,"type":"image_generation_call","result":"payload-a","size":"1024x1024"}}`))
		counter.AddSSEData([]byte(`{"type":"response.output_item.done","item":{"id":false,"call_id":123,"type":"image_generation_call","result":"payload-b","size":"1536x1024"}}`))
		counter.AddSSEData([]byte(`{"type":"response.completed","response":{"output":[{"id":{},"call_id":[],"type":"image_generation_call","result":"payload-a"}]}}`))

		if got := counter.Count(); got != 2 {
			t.Errorf("expected 2 distinct images via content hash fallback, got %d", got)
		}
		wantSizes := []string{"1024x1024", "1536x1024"}
		if got := counter.Sizes(); !slices.Equal(got, wantSizes) {
			t.Errorf("expected sizes %v, got %v", wantSizes, got)
		}
	})
}
