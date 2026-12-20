package security

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"img-lite/internal/model"
)

func buildChatCompletionsURL(endpoint string) string {
	ep := strings.TrimRight(strings.TrimSpace(endpoint), "/")
	if ep == "" {
		ep = "https://api.openai.com/v1"
	}
	if strings.HasSuffix(ep, "/chat/completions") {
		return ep
	}
	return ep + "/chat/completions"
}

// CheckImageSafety calls an OpenAI-compatible multimodal vision endpoint using the lightweight WebP thumbnail.
func CheckImageSafety(ctx context.Context, cfg model.SystemSettings, thumbWebP []byte, mimeType string) error {
	apiKey := strings.TrimSpace(cfg.AIModAPIKey)
	if apiKey == "" {
		if cfg.AIModFailOpen {
			return nil
		}
		return fmt.Errorf("AI 内容审核未配置 API Key")
	}
	modelName := strings.TrimSpace(cfg.AIModModel)
	if modelName == "" {
		modelName = "gpt-4o-mini"
	}
	prompt := strings.TrimSpace(cfg.AIModPrompt)
	if prompt == "" {
		prompt = model.DefaultAIModPrompt
	}
	if mimeType == "" {
		mimeType = "image/webp"
	}

	dataURI := "data:" + mimeType + ";base64," + base64.StdEncoding.EncodeToString(thumbWebP)
	payload := map[string]any{
		"model":       modelName,
		"temperature": 0,
		"max_tokens":  180,
		"messages": []map[string]any{
			{
				"role": "user",
				"content": []map[string]any{
					{"type": "text", "text": prompt},
					{"type": "image_url", "image_url": map[string]string{"url": dataURI}},
				},
			},
		},
	}

	rawBody, _ := json.Marshal(payload)
	reqCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, buildChatCompletionsURL(cfg.AIModEndpoint), bytes.NewReader(rawBody))
	if err != nil {
		if cfg.AIModFailOpen {
			return nil
		}
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+apiKey)

	resp, err := (&http.Client{Timeout: 22 * time.Second}).Do(req)
	if err != nil {
		if cfg.AIModFailOpen {
			return nil
		}
		return fmt.Errorf("AI 审核服务请求超时: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		if cfg.AIModFailOpen {
			return nil
		}
		return fmt.Errorf("AI 审核接口返回异常 (HTTP %d)", resp.StatusCode)
	}
	const maxReply = 8192
	respBytes, readErr := io.ReadAll(io.LimitReader(resp.Body, maxReply+1))

	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if readErr != nil || len(respBytes) > maxReply || json.Unmarshal(respBytes, &parsed) != nil || len(parsed.Choices) == 0 {
		if cfg.AIModFailOpen {
			return nil
		}
		return fmt.Errorf("解析 AI 审核响应失败")
	}

	safe, reason, ok := parseImageVerdict(parsed.Choices[0].Message.Content)
	if !ok {
		if cfg.AIModFailOpen {
			return nil
		}
		return fmt.Errorf("AI 审核没有返回明确有效的结论")
	}
	if !safe {
		reason = strings.TrimSpace(reason)
		if reason == "" {
			reason = "包含违规或广告内容"
		}
		return fmt.Errorf("图片未通过安全审核：%s", reason)
	}
	return nil
}

func parseImageVerdict(text string) (safe bool, reason string, ok bool) {
	text = strings.TrimSpace(text)
	if prefix, rest, hasLine := strings.Cut(text, "\n"); hasLine &&
		(strings.TrimSpace(prefix) == "```" || strings.EqualFold(strings.TrimSpace(prefix), "```json")) {
		if inside, closed := strings.CutSuffix(strings.TrimSpace(rest), "```"); closed {
			text = strings.TrimSpace(inside)
		}
	}
	d := json.NewDecoder(strings.NewReader(text))
	if open, err := d.Token(); err != nil || open != json.Delim('{') {
		return false, "", false
	}
	var seenSafe bool
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return false, "", false
		}
		var value json.RawMessage
		if err := d.Decode(&value); err != nil {
			return false, "", false
		}
		switch key {
		case "safe":
			if seenSafe || (string(value) != "true" && string(value) != "false") {
				return false, "", false
			}
			seenSafe, safe = true, string(value) == "true"
		case "reason":
			_ = json.Unmarshal(value, &reason) // Optional display text.
		}
	}
	if end, err := d.Token(); err != nil || end != json.Delim('}') {
		return false, "", false
	}
	_, err := d.Token()
	return safe, reason, seenSafe && err == io.EOF
}
