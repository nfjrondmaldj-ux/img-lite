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

	"lsky-lite/internal/model"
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

	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
	if resp.StatusCode >= 300 {
		if cfg.AIModFailOpen {
			return nil
		}
		return fmt.Errorf("AI 审核接口返回异常 (HTTP %d)", resp.StatusCode)
	}

	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(respBytes, &parsed); err != nil || len(parsed.Choices) == 0 {
		if cfg.AIModFailOpen {
			return nil
		}
		return fmt.Errorf("解析 AI 审核响应失败")
	}

	txt := strings.TrimSpace(parsed.Choices[0].Message.Content)
	// Strip markdown fences if model included ```json ... ```
	if start := strings.IndexByte(txt, '{'); start >= 0 {
		if end := strings.LastIndexByte(txt, '}'); end > start {
			txt = txt[start : end+1]
		}
	}

	var verdict struct {
		Safe   bool   `json:"safe"`
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal([]byte(txt), &verdict); err != nil {
		low := strings.ToLower(txt)
		if strings.Contains(low, `"safe":false`) || strings.Contains(low, `"safe": false`) {
			return fmt.Errorf("图片未通过内容安全审核")
		}
		return nil
	}
	if !verdict.Safe {
		reason := strings.TrimSpace(verdict.Reason)
		if reason == "" {
			reason = "包含违规或广告内容"
		}
		return fmt.Errorf("图片未通过安全审核：%s", reason)
	}
	return nil
}
