package lmfpd

import (
	"errors"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	formatResponses = "responses"
	formatOpenAI    = "openai"
	formatAnthropic = "anthropic"
	formatGemini    = "gemini"
	// speedBeta is the Anthropic beta header that enables the `speed` field.
	speedBeta = "fast-mode-2026-02-01"
)

// options is a validated DetectConfig with the defaults filled in.
type options struct {
	baseURL, apiKey, model string
	format                 string
	effort, serviceTier    string
	stream, strict         bool
	count, parallel        int
	// timeout is rounded to whole milliseconds, like the CLI.
	timeout time.Duration
}

var (
	errInvalidURL = errors.New("Base URL must be a valid HTTP or HTTPS URL.")
	errURLParts   = errors.New("Base URL must use HTTP or HTTPS without credentials, a query, or a fragment.")
	geminiModel   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
	geminiMethod  = regexp.MustCompile(`:(generateContent|streamGenerateContent)$`)
	geminiURL     = regexp.MustCompile(`^(.*?/models/)([^/]+):(generateContent|streamGenerateContent)$`)
	geminiBudget  = regexp.MustCompile(`^(-1|[0-9]+)$`)
)

// detectOptions validates a config in the TypeScript SDK's order and fills the defaults.
func detectOptions(c DetectConfig) (*options, error) {
	o := &options{
		baseURL: strings.TrimSpace(c.BaseURL), apiKey: strings.TrimSpace(c.APIKey), model: strings.TrimSpace(c.Model),
		effort: c.Effort, serviceTier: c.ServiceTier, stream: !c.NoStream, strict: c.Strict,
		count: c.Count, parallel: c.Parallel,
	}
	if o.baseURL == "" || o.apiKey == "" || o.model == "" {
		return nil, errors.New("base_url, api_key, and model are required.")
	}
	switch c.API {
	case "", APIResponses:
		o.format = formatResponses
	case APIChatCompletions:
		o.format = formatOpenAI
	case APIMessages:
		o.format = formatAnthropic
	case APIGemini:
		o.format = formatGemini
	default:
		return nil, errors.New("api must be responses, chat_completions, messages, or gemini.")
	}
	switch o.serviceTier {
	case "":
		o.serviceTier = "default"
	case "flex", "default", "fast", "ultrafast":
	default:
		return nil, errors.New("service_tier must be flex, default, fast, or ultrafast.")
	}
	if o.count == 0 {
		o.count = 3
	}
	if o.count < 1 || o.count > 3 {
		return nil, errors.New("count must be an integer from 1 to 3.")
	}
	if o.parallel == 0 {
		o.parallel = 3
	}
	if o.parallel < 1 || o.parallel > 3 {
		return nil, errors.New("parallel must be an integer from 1 to 3.")
	}
	timeout := c.Timeout
	if timeout == 0 {
		timeout = 120 * time.Second
	} else if timeout > 0 {
		if timeout < time.Millisecond || timeout > 2147483647*time.Millisecond {
			return nil, errors.New("timeout must be 0 (no timeout) or between 0.001 and 2147483.647 seconds.")
		}
		timeout = (timeout + time.Millisecond/2) / time.Millisecond * time.Millisecond
	} else {
		timeout = 0
	}
	if o.strict && o.count != 3 {
		return nil, errors.New("strict requires count 3.")
	}
	if _, err := o.endpoint(); err != nil {
		return nil, err
	}
	o.parallel = min(o.parallel, o.count)
	o.timeout = timeout
	return o, nil
}

// endpoint ports shared/detect-request.ts requestEndpoint.
func (o *options) endpoint() (string, error) {
	u, err := url.Parse(o.baseURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", errInvalidURL
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.Fragment != "" || (u.RawQuery != "" && o.format != formatGemini) {
		return "", errURLParts
	}
	path := strings.TrimRight(u.EscapedPath(), "/")
	suffix := "/chat/completions"
	switch o.format {
	case formatResponses:
		suffix = "/responses"
	case formatAnthropic:
		suffix = "/messages"
	}
	otherEndpoint := strings.HasSuffix(path, "/responses") || strings.HasSuffix(path, "/messages") || strings.HasSuffix(path, "/chat/completions")
	if o.format == formatGemini {
		path, u.RawQuery, err = o.geminiEndpoint(path, u.RawQuery, otherEndpoint)
		if err != nil {
			return "", err
		}
	} else if geminiMethod.MatchString(path) || (otherEndpoint && !strings.HasSuffix(path, suffix)) {
		return "", errors.New("The endpoint in --baseurl does not match --api.")
	} else if !strings.HasSuffix(path, suffix) {
		if path == "" {
			path = "/v1"
		}
		path += suffix
	}
	if u.Path, err = url.PathUnescape(path); err != nil {
		return "", errInvalidURL
	}
	u.RawPath, u.ForceQuery = path, false
	return u.String(), nil
}

func (o *options) geminiEndpoint(path, query string, otherEndpoint bool) (string, string, error) {
	model := strings.TrimPrefix(o.model, "models/")
	if !geminiModel.MatchString(model) {
		return "", "", errors.New("Use a Gemini model ID, optionally prefixed with models/.")
	}
	full := geminiURL.FindStringSubmatch(path)
	if query != "" && !(full != nil && full[3] == "streamGenerateContent" && query == "alt=sse") {
		return "", "", errors.New("Gemini streaming endpoints only accept the query ?alt=sse.")
	}
	if full != nil {
		if full[2] != model {
			return "", "", errors.New("The Gemini endpoint model does not match the configured model.")
		}
		path = strings.TrimSuffix(full[1], "/")
	} else if geminiMethod.MatchString(path) || otherEndpoint {
		return "", "", errors.New("The endpoint does not match the Gemini API.")
	}
	if path == "" {
		path = "/v1beta"
	}
	if !strings.HasSuffix(path, "/models") {
		path += "/models"
	}
	if o.stream {
		return path + "/" + model + ":streamGenerateContent", "alt=sse", nil
	}
	return path + "/" + model + ":generateContent", "", nil
}

func (o *options) geminiBody(prompt string) (map[string]any, error) {
	body := map[string]any{"contents": []map[string]any{
		{"role": "user", "parts": []map[string]string{{"text": prompt}}},
	}}
	effort := strings.ToLower(strings.TrimSpace(o.effort))
	if effort != "" && effort != "default" {
		var thinking map[string]any
		switch effort {
		case "minimal", "low", "medium", "high", "xhigh":
			thinking = map[string]any{"thinkingLevel": strings.ToUpper(effort)}
		case "none":
			thinking = map[string]any{"thinkingBudget": 0}
		default:
			budget, err := strconv.ParseInt(effort, 10, 32)
			if err != nil || !geminiBudget.MatchString(effort) {
				return nil, errors.New("Use a Gemini thinking level (minimal, low, medium, high, xhigh) or a numeric thinking budget.")
			}
			thinking = map[string]any{"thinkingBudget": budget}
		}
		body["generationConfig"] = map[string]any{"thinkingConfig": thinking}
	}
	switch o.serviceTier {
	case "flex":
		body["service_tier"] = "flex"
	case "fast":
		body["service_tier"] = "priority"
	case "ultrafast":
		return nil, errors.New("Gemini API service tiers are default, flex, and priority (fast).")
	}
	return body, nil
}

// buildRequest ports shared/detect-request.ts buildDetectRequest with shared/completion-request.ts completionBody.
func buildRequest(o *options, prompt string) (*Request, error) {
	endpoint, err := o.endpoint()
	if err != nil {
		return nil, err
	}
	accept := "application/json"
	if o.stream {
		accept = "text/event-stream"
	}
	headers := map[string]string{"Content-Type": "application/json", "Accept": accept}
	if o.format == formatGemini {
		headers["x-goog-api-key"] = o.apiKey
		body, err := o.geminiBody(prompt)
		if err != nil {
			return nil, err
		}
		return &Request{URL: endpoint, Headers: headers, Body: body}, nil
	}
	sendsTier := o.serviceTier != "default"
	if o.format == formatAnthropic {
		headers["x-api-key"] = o.apiKey
		headers["anthropic-version"] = "2023-06-01"
		if sendsTier {
			headers["anthropic-beta"] = speedBeta
		}
	} else {
		headers["Authorization"] = "Bearer " + o.apiKey
	}
	messages := []map[string]any{{"role": "user", "content": prompt}}
	setsEffort := o.effort != "" && o.effort != "default"
	var body map[string]any
	switch o.format {
	case formatAnthropic:
		body = map[string]any{"model": o.model, "messages": messages, "max_tokens": 8192, "stream": o.stream}
		if o.effort == "none" {
			body["thinking"] = map[string]any{"type": "disabled"}
		} else if setsEffort {
			body["thinking"] = map[string]any{"type": "adaptive"}
			body["output_config"] = map[string]any{"effort": o.effort}
		}
		if sendsTier {
			body["speed"] = o.serviceTier
		}
	case formatResponses:
		// buildDetectRequest deletes max_output_tokens here and max_tokens for Chat Completions.
		body = map[string]any{"model": o.model, "input": messages, "stream": o.stream, "store": false}
		if setsEffort {
			body["reasoning"] = map[string]any{"effort": o.effort}
		}
		if sendsTier {
			body["service_tier"] = o.serviceTier
		}
	default:
		body = map[string]any{"model": o.model, "messages": messages, "stream": o.stream}
		if setsEffort {
			body["reasoning_effort"] = o.effort
		}
		if sendsTier {
			body["service_tier"] = o.serviceTier
		}
		// Chat Completions streams report usage only on request.
		if o.stream {
			body["stream_options"] = map[string]any{"include_usage": true}
		}
	}
	return &Request{URL: endpoint, Headers: headers, Body: body}, nil
}
