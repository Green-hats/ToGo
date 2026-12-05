package provider

import "togo/server/internal/asr"

// speechBuilder is one speech protocol. protocol is the value the ASR client
// already understands: "deepseek" posts to /v1/tools/asr, "openai" posts to
// /audio/transcriptions. A future provider that speaks neither registers its
// own ASRBuilder instead of adding another branch here.
func speechBuilder(protocol, baseURL, model string) ASRBuilder {
	return ASRBuilder{
		DefaultBaseURL: baseURL,
		DefaultModel:   model,
		New: func(ep Endpoint) (Transcriber, error) {
			return asr.New(asr.Config{
				BaseURL:  ep.BaseURL,
				APIKey:   ep.APIKey,
				Model:    ep.Model,
				Protocol: protocol,
				Timeout:  ep.Timeout,
			}), nil
		},
	}
}
