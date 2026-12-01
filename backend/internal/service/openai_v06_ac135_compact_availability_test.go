package service

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

// V06-AC135: port the source discriminator for code-less model availability
// errors. Feature and parameter rejections must not enter Compact replay.
func TestV06AC135CompactRequiresExplicitModelAvailabilityMessage(t *testing.T) {
	for _, tt := range []struct {
		name    string
		message string
		want    bool
	}{
		{"requested model unsupported", "The requested model is not supported", true},
		{"named model missing", "The model `fixture-model` does not exist", true},
		{"explicit unsupported model", "unsupported model: fixture-model", true},
		{"unsupported output format", "This model output format is not supported", false},
		{"requested model output format", "The requested model output format is not supported", false},
		{"unsupported parameter", "Parameter tools is not supported for this model", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			body, err := json.Marshal(map[string]any{"error": map[string]string{"message": tt.message}})
			require.NoError(t, err)
			require.Equal(t, tt.want, isOpenAICompactModelFailure(http.StatusBadRequest, body))
		})
	}
}
