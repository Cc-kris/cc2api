package domain

// GroupModelsListConfig controls the optional custom /v1/models response list.
// It only shapes the public listing. It does not change account whitelists,
// model mapping, or scheduling.
type GroupModelsListConfig struct {
	Enabled bool     `json:"enabled"`
	Models  []string `json:"models,omitempty"`
}
