package domain

// OpenAIMessagesDispatchModelConfig controls how Anthropic /v1/messages
// requests are mapped onto OpenAI/Codex models.
type OpenAIMessagesDispatchModelConfig struct {
	// Absent/false preserves existing groups; true keeps dispatch without model substitution.
	DisableModelMapping bool              `json:"disable_model_mapping,omitempty"`
	OpusMappedModel     string            `json:"opus_mapped_model,omitempty"`
	SonnetMappedModel   string            `json:"sonnet_mapped_model,omitempty"`
	HaikuMappedModel    string            `json:"haiku_mapped_model,omitempty"`
	ExactModelMappings  map[string]string `json:"exact_model_mappings,omitempty"`
}
