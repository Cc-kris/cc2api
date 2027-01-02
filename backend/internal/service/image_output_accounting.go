package service

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/tidwall/gjson"
)

type openAIImageOutputCounter struct {
	seen         map[string]struct{}
	seenSizes    map[string]string
	seenOrder    []string
	dataSizes    []string
	count        int
	maxDataCount int
}

func newOpenAIImageOutputCounter() *openAIImageOutputCounter {
	return &openAIImageOutputCounter{
		seen:      make(map[string]struct{}),
		seenSizes: make(map[string]string),
	}
}

type openAIImageOutputCounterSnapshot struct {
	seen         map[string]struct{}
	seenSizes    map[string]string
	seenOrder    []string
	dataSizes    []string
	count        int
	maxDataCount int
}

func (c *openAIImageOutputCounter) Snapshot() openAIImageOutputCounterSnapshot {
	if c == nil || (c.count == 0 && c.maxDataCount == 0 && len(c.seen) == 0 && len(c.seenSizes) == 0 && len(c.seenOrder) == 0 && len(c.dataSizes) == 0) {
		return openAIImageOutputCounterSnapshot{}
	}
	snap := openAIImageOutputCounterSnapshot{
		seen:         make(map[string]struct{}, len(c.seen)),
		seenSizes:    make(map[string]string, len(c.seenSizes)),
		seenOrder:    append([]string(nil), c.seenOrder...),
		dataSizes:    append([]string(nil), c.dataSizes...),
		count:        c.count,
		maxDataCount: c.maxDataCount,
	}
	for k := range c.seen {
		snap.seen[k] = struct{}{}
	}
	for k, v := range c.seenSizes {
		snap.seenSizes[k] = v
	}
	return snap
}

func (c *openAIImageOutputCounter) Restore(snap openAIImageOutputCounterSnapshot) {
	if c == nil {
		return
	}
	if c.seen == nil {
		c.seen = make(map[string]struct{}, len(snap.seen))
	} else {
		clear(c.seen)
	}
	for k := range snap.seen {
		c.seen[k] = struct{}{}
	}
	if c.seenSizes == nil {
		c.seenSizes = make(map[string]string, len(snap.seenSizes))
	} else {
		clear(c.seenSizes)
	}
	for k, v := range snap.seenSizes {
		c.seenSizes[k] = v
	}
	c.seenOrder = append(c.seenOrder[:0], snap.seenOrder...)
	c.dataSizes = append(c.dataSizes[:0], snap.dataSizes...)
	c.count = snap.count
	c.maxDataCount = snap.maxDataCount
}

func (c *openAIImageOutputCounter) Count() int {
	if c == nil {
		return 0
	}
	if c.maxDataCount > c.count {
		return c.maxDataCount
	}
	return c.count
}

func (c *openAIImageOutputCounter) Sizes() []string {
	if c == nil {
		return nil
	}
	sizes := make([]string, 0, len(c.seenOrder)+len(c.dataSizes))
	for _, key := range c.seenOrder {
		if size := strings.TrimSpace(c.seenSizes[key]); size != "" {
			sizes = append(sizes, size)
		}
	}
	if len(sizes) == 0 && len(c.dataSizes) > 0 {
		sizes = append(sizes, c.dataSizes...)
	}
	if len(sizes) == 0 {
		return nil
	}
	return sizes
}

func (c *openAIImageOutputCounter) AddJSONResponse(body []byte) {
	if c == nil || len(body) == 0 || !gjson.ValidBytes(body) {
		return
	}
	c.addDataArray(gjson.GetBytes(body, "data"))
	c.addOutputArray(gjson.GetBytes(body, "output"))
	c.addOutputArray(gjson.GetBytes(body, "response.output"))
}

func (c *openAIImageOutputCounter) AddSSEData(data []byte) {
	if c == nil || len(data) == 0 || strings.TrimSpace(string(data)) == "[DONE]" || !gjson.ValidBytes(data) {
		return
	}
	root := gjson.ParseBytes(data)
	c.addDataArray(root.Get("data"))
	eventType := trimmedGJSONString(root.Get("type"))
	switch eventType {
	case "response.output_item.done":
		c.addImageOutputItem(root.Get("item"))
	case "response.completed", "response.done":
		c.addOutputArray(root.Get("response.output"))
	case "image_generation.completed", "image_edit.completed":
		if item := root.Get("item"); item.Exists() {
			c.addImageOutputItem(item)
			return
		}
		if output := root.Get("output"); output.Exists() {
			c.addImageOutputItem(output)
			return
		}
		c.addImageOutputItem(root)
	}
}

func (c *openAIImageOutputCounter) AddSSEBody(body string) {
	if c == nil || strings.TrimSpace(body) == "" {
		return
	}
	forEachOpenAISSEDataPayload(body, c.AddSSEData)
}

func (c *openAIImageOutputCounter) addDataArray(data gjson.Result) {
	if !data.IsArray() {
		return
	}
	items := data.Array()
	imageCount := 0
	sizes := make([]string, 0, len(items))
	for _, item := range items {
		if !item.IsObject() {
			continue
		}
		hasImageOutput := trimmedGJSONString(item.Get("url")) != "" ||
			trimmedGJSONString(item.Get("b64_json")) != ""
		if !hasImageOutput {
			continue
		}
		imageCount++
		if size := trimmedGJSONString(item.Get("size")); size != "" {
			sizes = append(sizes, size)
		}
	}
	if imageCount > c.maxDataCount {
		c.maxDataCount = imageCount
	}
	if len(sizes) > 0 {
		c.dataSizes = sizes
	}
}

func (c *openAIImageOutputCounter) addOutputArray(output gjson.Result) {
	if !output.IsArray() {
		return
	}
	output.ForEach(func(_, item gjson.Result) bool {
		c.addImageOutputItem(item)
		return true
	})
}

func (c *openAIImageOutputCounter) addImageOutputItem(item gjson.Result) {
	if !item.Exists() || !item.IsObject() {
		return
	}
	typeField := item.Get("type")
	if typeField.Exists() {
		itemType := trimmedGJSONString(typeField)
		if itemType != "image_generation_call" && itemType != "image_generation.completed" && itemType != "image_edit.completed" {
			return
		}
	}
	if strings.Contains(strings.ToLower(item.Raw), "partial_image") {
		return
	}
	result := trimmedGJSONString(item.Get("result"))
	if result == "" {
		result = trimmedGJSONString(item.Get("b64_json"))
	}
	if result == "" {
		result = trimmedGJSONString(item.Get("url"))
	}
	if result == "" {
		return
	}
	key := trimmedGJSONString(item.Get("id"))
	if key == "" {
		key = trimmedGJSONString(item.Get("call_id"))
	}
	if key == "" {
		key = hashOpenAIImageOutputResult(result)
	}
	if key == "" {
		return
	}
	size := trimmedGJSONString(item.Get("size"))
	if _, exists := c.seen[key]; exists {
		if size != "" && strings.TrimSpace(c.seenSizes[key]) == "" {
			c.seenSizes[key] = size
		}
		return
	}
	c.seen[key] = struct{}{}
	c.seenOrder = append(c.seenOrder, key)
	if size != "" {
		c.seenSizes[key] = size
	}
	c.count++
}

func trimmedGJSONString(r gjson.Result) string {
	if r.Type != gjson.String {
		return ""
	}
	return strings.TrimSpace(r.Str)
}

func hashOpenAIImageOutputResult(result string) string {
	result = strings.TrimSpace(result)
	if result == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(result))
	return hex.EncodeToString(sum[:])
}

func countOpenAIResponseImageOutputsFromJSONBytes(body []byte) int {
	counter := newOpenAIImageOutputCounter()
	counter.AddJSONResponse(body)
	return counter.Count()
}

func collectOpenAIResponseImageOutputSizesFromJSONBytes(body []byte) []string {
	counter := newOpenAIImageOutputCounter()
	counter.AddJSONResponse(body)
	return counter.Sizes()
}

func countOpenAIImageOutputsFromSSEBody(body string) int {
	counter := newOpenAIImageOutputCounter()
	counter.AddSSEBody(body)
	return counter.Count()
}

func collectOpenAIImageOutputSizesFromSSEBody(body string) []string {
	counter := newOpenAIImageOutputCounter()
	counter.AddSSEBody(body)
	return counter.Sizes()
}
