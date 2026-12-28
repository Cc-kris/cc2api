package typesafe

import (
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestValidateSystemOneRequestValidQuestionTypes(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
	}{
		{"noul string state", `{"model":"jev-latest","state":"sample","questions":{"safety":{"type":"noul","instructions":"Evaluate safety","criteria":{"safe":"No harm"}}}}`},
		{"choice object state", `{"model":"jev-latest","state":{"text":"sample"},"questions":{"label":{"type":"choice","instructions":{"task":"Classify"},"criteria":{"safe":"Allowed","unsafe":null}}},"stream":false}`},
		{"score array state", `{"model":"jev-latest","state":["sample"],"questions":{"quality":{"type":"score","instructions":["Rate quality"],"criteria":["poor","good"]}}}`},
		{"noul omitted instructions", `{"model":"jev-latest","state":"sample","questions":{"q":{"type":"noul"}}}`},
		{"noul nullable instructions and criteria", `{"model":"jev-latest","state":"sample","questions":{"q":{"type":"noul","instructions":null,"criteria":null}}}`},
		{"noul structured descriptions", `{"model":"jev-latest","state":"sample","questions":{"q":{"type":"noul","criteria":{"true":{"examples":["yes",null]},"false":["no",null],"extension":42}}}}`},
		{"choice structured descriptions", `{"model":"jev-latest","state":"sample","questions":{"q":{"type":"choice","instructions":null,"criteria":{"a":{"description":"A","extra":null},"b":["B",null],"c":null}}}}`},
		{"choice empty criteria", `{"model":"jev-latest","state":"sample","questions":{"q":{"type":"choice","criteria":{}}}}`},
		{"score one level", `{"model":"jev-latest","state":"sample","questions":{"q":{"type":"score","criteria":["only"]}}}`},
		{"score object level", `{"model":"jev-latest","state":"sample","questions":{"q":{"type":"score","instructions":null,"criteria":[{"description":"only","extra":null}]}}}`},
		{"score array level", `{"model":"jev-latest","state":"sample","questions":{"q":{"type":"score","criteria":[["only",null]]}}}`},
		{"native extensions preserved", `{"model":"jev-latest","state":"sample","questions":{"q":{"type":"noul","extension":{"kept":true}}},"extension":[1,null]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model, err := ValidateSystemOneRequest([]byte(tc.body))
			require.NoError(t, err)
			require.Equal(t, JevLatestModel, model)
		})
	}
}

func TestValidateSystemOneRequestRejectsInvalidRequests(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		want string
	}{
		{"invalid json", `{`, "invalid JSON"},
		{"missing model", `{"state":"x","questions":{"q":{"type":"noul","instructions":"x"}}}`, "model"},
		{"illegal model", `{"model":"jev-old","state":"x","questions":{"q":{"type":"noul","instructions":"x"}}}`, "jev-latest"},
		{"model with whitespace", `{"model":" jev-latest ","state":"x","questions":{"q":{"type":"noul","instructions":"x"}}}`, "jev-latest"},
		{"missing state", `{"model":"jev-latest","questions":{"q":{"type":"noul","instructions":"x"}}}`, "state"},
		{"scalar state", `{"model":"jev-latest","state":42,"questions":{"q":{"type":"noul","instructions":"x"}}}`, "state"},
		{"empty questions", `{"model":"jev-latest","state":"x","questions":{}}`, "questions"},
		{"array questions", `{"model":"jev-latest","state":"x","questions":[{"type":"noul"}]}`, "questions must be a non-empty object"},
		{"null questions", `{"model":"jev-latest","state":"x","questions":null}`, "questions must be a non-empty object"},
		{"unknown question type", `{"model":"jev-latest","state":"x","questions":{"q":{"type":"boolean","instructions":"x"}}}`, "unsupported type"},
		{"question type with whitespace", `{"model":"jev-latest","state":"x","questions":{"q":{"type":" noul ","instructions":"x"}}}`, "unsupported type"},
		{"noul criteria array", `{"model":"jev-latest","state":"x","questions":{"q":{"type":"noul","instructions":"x","criteria":[]}}}`, "noul criteria"},
		{"noul numeric description", `{"model":"jev-latest","state":"x","questions":{"q":{"type":"noul","criteria":{"true":1}}}}`, "noul criteria"},
		{"noul boolean description", `{"model":"jev-latest","state":"x","questions":{"q":{"type":"noul","criteria":{"false":false}}}}`, "noul criteria"},
		{"missing choice criteria", `{"model":"jev-latest","state":"x","questions":{"q":{"type":"choice"}}}`, "choice criteria"},
		{"null choice criteria", `{"model":"jev-latest","state":"x","questions":{"q":{"type":"choice","criteria":null}}}`, "choice criteria"},
		{"choice criteria array", `{"model":"jev-latest","state":"x","questions":{"q":{"type":"choice","criteria":[]}}}`, "choice criteria"},
		{"choice numeric value", `{"model":"jev-latest","state":"x","questions":{"q":{"type":"choice","instructions":"x","criteria":{"one":1}}}}`, "choice criteria"},
		{"missing score criteria", `{"model":"jev-latest","state":"x","questions":{"q":{"type":"score"}}}`, "score criteria"},
		{"empty score criteria", `{"model":"jev-latest","state":"x","questions":{"q":{"type":"score","criteria":[]}}}`, "score criteria"},
		{"null score criteria", `{"model":"jev-latest","state":"x","questions":{"q":{"type":"score","criteria":null}}}`, "score criteria"},
		{"score map is not wire protocol", `{"model":"jev-latest","state":"x","questions":{"q":{"type":"score","criteria":{"0":"low"}}}}`, "score criteria"},
		{"numeric score level", `{"model":"jev-latest","state":"x","questions":{"q":{"type":"score","criteria":["low",2]}}}`, "score criteria"},
		{"null score level", `{"model":"jev-latest","state":"x","questions":{"q":{"type":"score","criteria":[null]}}}`, "score criteria"},
		{"numeric instructions", `{"model":"jev-latest","state":"x","questions":{"q":{"type":"noul","instructions":1}}}`, "instructions"},
		{"boolean instructions", `{"model":"jev-latest","state":"x","questions":{"q":{"type":"choice","instructions":true,"criteria":{}}}}`, "instructions"},
		{"stream true", `{"model":"jev-latest","state":"x","questions":{"q":{"type":"noul","instructions":"x"}},"stream":true}`, "streaming"},
		{"case variant model smuggles upstream model", `{"model":"jev-pro","MODEL":"jev-latest","state":"x","questions":{"q":{"type":"noul"}}}`, `must be written as "model"`},
		{"case variant stream hides streaming", `{"model":"jev-latest","state":"x","questions":{"q":{"type":"noul"}},"stream":true,"Stream":false}`, `must be written as "stream"`},
		{"unicode fold variant state", `{"model":"jev-latest","state":"x","ſtate":"y","questions":{"q":{"type":"noul"}}}`, `must be written as "state"`},
		{"duplicate model", `{"model":"jev-pro","model":"jev-latest","state":"x","questions":{"q":{"type":"noul"}}}`, `duplicate field "model"`},
		{"escaped duplicate model", `{"\u006dodel":"jev-pro","model":"jev-latest","state":"x","questions":{"q":{"type":"noul"}}}`, `duplicate field "model"`},
		{"duplicate state", `{"model":"jev-latest","state":"benign","state":"payload","questions":{"q":{"type":"noul"}}}`, `duplicate field "state"`},
		{"duplicate question id", `{"model":"jev-latest","state":"x","questions":{"q":{"type":"noul"},"q":{"type":"noul"}}}`, `duplicate field "q"`},
		{"duplicate question instructions", `{"model":"jev-latest","state":"x","questions":{"q":{"type":"noul","instructions":"a","instructions":"b"}}}`, `duplicate field "instructions"`},
		{"case variant question type", `{"model":"jev-latest","state":"x","questions":{"q":{"type":"noul","Type":"choice"}}}`, `must be written as "type"`},
		{"nested duplicate key in state", `{"model":"jev-latest","state":{"nested":{"k":"a","k":"b"}},"questions":{"q":{"type":"noul"}}}`, `duplicate field "k"`},
		{"nested duplicate key in question criteria", `{"model":"jev-latest","state":"x","questions":{"q":{"type":"choice","criteria":{"a":"1","a":"2"}}}}`, `duplicate field "a"`},
		{"nested duplicate key in array element", `{"model":"jev-latest","state":[{"x":1,"x":2}],"questions":{"q":{"type":"noul"}}}`, `duplicate field "x"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ValidateSystemOneRequest([]byte(tc.body))
			require.Error(t, err)
			require.Contains(t, err.Error(), tc.want)
			if tc.name == "stream true" {
				require.True(t, errors.Is(err, ErrStreamingUnsupported))
			}
		})
	}
}

func TestDecodeSystemOneResponseToleratesUsageShapes(t *testing.T) {
	for _, tc := range []struct {
		name          string
		body          string
		model         string
		input, output int
	}{
		{"integers", `{"model":"jev-1","usage":{"input_tokens":12,"output_tokens":3}}`, "jev-1", 12, 3},
		{"floats", `{"model":"jev-1","usage":{"input_tokens":12.0,"output_tokens":2.6}}`, "jev-1", 12, 3},
		{"numeric strings", `{"usage":{"input_tokens":"15","output_tokens":" 4 "}}`, "", 15, 4},
		{"non numeric usage", `{"model":7,"usage":{"input_tokens":"many","output_tokens":null}}`, "", 0, 0},
		{"nan and inf strings", `{"usage":{"input_tokens":"NaN","output_tokens":"Infinity"}}`, "", 0, 0},
		{"float overflow inf", `{"usage":{"input_tokens":1e400,"output_tokens":"-1e400"}}`, "", 0, 0},
		{"capped large finite count", `{"usage":{"input_tokens":1e15,"output_tokens":"999999999999999"}}`, "", 1 << 40, 1 << 40},
		{"negative usage", `{"usage":{"input_tokens":-5,"output_tokens":"-2.5"}}`, "", 0, 0},
		{"usage not object", `{"model":"jev-1","usage":"none","answers":{}}`, "jev-1", 0, 0},
		{"missing usage", `{"answers":{}}`, "", 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			decoded, err := DecodeSystemOneResponse(strings.NewReader(tc.body))
			require.NoError(t, err)
			require.Equal(t, []byte(tc.body), decoded.Body)
			require.Equal(t, tc.model, decoded.Model)
			require.Equal(t, tc.input, decoded.Usage.InputTokens)
			require.Equal(t, tc.output, decoded.Usage.OutputTokens)
		})
	}
}

func TestDecodeSystemOneResponseRejectsNonObjects(t *testing.T) {
	for _, body := range []string{`[]`, `"text"`, `null`, `{`, `data: {}`} {
		_, err := DecodeSystemOneResponse(strings.NewReader(body))
		require.Error(t, err, body)
	}
	_, err := DecodeSystemOneResponse(strings.NewReader(`{"pad":"` + strings.Repeat("a", MaxSystemOneResponseBytes) + `"}`))
	require.ErrorIs(t, err, ErrSystemOneResponseTooLarge)
}

func TestExtractSystemOneTextsDeterministicKeyOrder(t *testing.T) {
	bodyA := []byte(`{
		"model": "jev-latest",
		"stream": false,
		"state": {"z_key": "z_val", "a_key": ["first", {"b": "2", "a": "1"}, "third"]},
		"questions": {
			"q_beta": {"type": "noul", "ext_z": "ez", "instructions": "inst beta", "criteria": {"true": "yes", "false": "no"}, "ext_a": "ea"},
			"q_alpha": {"type": "score", "criteria": ["level-0", {"b": "hb", "a": "ha"}]}
		},
		"z_top": {"k2": "v2", "k1": "v1"},
		"a_top": "top-a"
	}`)
	bodyB := []byte(`{
		"a_top": "top-a",
		"z_top": {"k1": "v1", "k2": "v2"},
		"questions": {
			"q_alpha": {"criteria": ["level-0", {"a": "ha", "b": "hb"}], "type": "score"},
			"q_beta": {"ext_a": "ea", "criteria": {"false": "no", "true": "yes"}, "instructions": "inst beta", "ext_z": "ez", "type": "noul"}
		},
		"state": {"a_key": ["first", {"a": "1", "b": "2"}, "third"], "z_key": "z_val"},
		"stream": false,
		"model": "jev-latest"
	}`)

	gotA, err := ExtractSystemOneTextsFromJSON(bodyA)
	require.NoError(t, err)
	gotB, err := ExtractSystemOneTextsFromJSON(bodyB)
	require.NoError(t, err)
	require.Equal(t, gotA, gotB)
	require.Equal(t, []string{
		"q_alpha", "level-0", "a", "ha", "b", "hb",
		"q_beta", "false", "no", "true", "yes", "ext_a", "ea", "ext_z", "ez", "inst beta",
		"a_top", "top-a",
		"z_top", "k1", "v1", "k2", "v2",
		"a_key", "first", "a", "1", "b", "2", "third", "z_key", "z_val",
	}, gotA)
	require.NotContains(t, gotA, "noul")
	require.NotContains(t, gotA, "score")
	require.NotContains(t, gotA, "jev-latest")
}

func TestExtractSystemOneTextsFromJSONLargeNumberAndErrors(t *testing.T) {
	// 1e400 overflows float64 but is syntactically valid JSON accepted by ValidateSystemOneRequest.
	largeNumBody := []byte(`{"model":"jev-latest","state":{"big":1e400,"payload":"must audit this"},"questions":{"q":{"type":"noul","instructions":"check"}}}`)
	model, err := ValidateSystemOneRequest(largeNumBody)
	require.NoError(t, err)
	require.Equal(t, JevLatestModel, model)

	texts, err := ExtractSystemOneTextsFromJSON(largeNumBody)
	require.NoError(t, err)
	require.Equal(t, []string{"q", "check", "big", "payload", "must audit this"}, texts)

	// Valid JSON containing no client text returns empty slice with nil error.
	noText, err := ExtractSystemOneTextsFromJSON([]byte(`{"model":"jev-latest","state":[1,2,1e400],"questions":{}}`))
	require.NoError(t, err)
	require.Empty(t, noText)

	// Malformed or trailing-token JSON must return an explicit decode error.
	for _, invalid := range []string{"", "   ", "{", `{"state":"ok"} trailing`} {
		_, err := ExtractSystemOneTextsFromJSON([]byte(invalid))
		require.Error(t, err, invalid)
	}
}
