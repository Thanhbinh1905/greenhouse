package engine

import (
	"bytes"
	"encoding/json"
	"io"
)

const (
	maxReviewEventBytes   = 2 * 1024 * 1024
	reviewOutputTailBytes = 4096
)

type reviewOutput struct {
	w         io.Writer
	line      []byte
	discard   bool
	rawBytes  int64
	keptBytes int64
	tail      []byte
}

func newReviewOutput(w io.Writer) *reviewOutput {
	return &reviewOutput{w: w}
}

func (r *reviewOutput) Write(p []byte) (int, error) {
	n := len(p)
	r.rawBytes += int64(n)
	r.captureTail(p)
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		chunk := p
		newline := i >= 0
		if newline {
			chunk = p[:i]
		}
		r.appendLine(chunk)
		if newline {
			r.finishLine()
			p = p[i+1:]
		} else {
			p = nil
		}
	}
	return n, nil
}

func (r *reviewOutput) captureTail(p []byte) {
	if len(p) >= reviewOutputTailBytes {
		r.tail = append(r.tail[:0], p[len(p)-reviewOutputTailBytes:]...)
		return
	}
	if len(r.tail)+len(p) > reviewOutputTailBytes {
		r.tail = append(r.tail[:0], r.tail[len(r.tail)+len(p)-reviewOutputTailBytes:]...)
	}
	r.tail = append(r.tail, p...)
}

func (r *reviewOutput) Flush() {
	if r.discard || len(r.line) > 0 {
		r.finishLine()
	}
}

func (r *reviewOutput) appendLine(p []byte) {
	if r.discard {
		return
	}
	if len(r.line)+len(p) > maxReviewEventBytes {
		r.line = r.line[:0]
		r.discard = true
		return
	}
	r.line = append(r.line, p...)
}

func (r *reviewOutput) finishLine() {
	if !r.discard {
		var event struct {
			Type    string `json:"type"`
			Aborted *bool  `json:"aborted"`
			Reason  string `json:"reason"`
		}
		if json.Unmarshal(r.line, &event) == nil {
			switch event.Type {
			case "agent_settled":
				if event.Aborted != nil {
					encoded, _ := json.Marshal(map[string]any{"type": event.Type, "aborted": *event.Aborted})
					r.writeKept(encoded)
					r.writeKept([]byte{'\n'})
				}
			case "compaction_start":
				encoded, _ := json.Marshal(map[string]string{"type": event.Type, "reason": event.Reason})
				r.writeKept(encoded)
				r.writeKept([]byte{'\n'})
			case "message_end":
				if event, ok := compactPiMessage(r.line); ok {
					encoded, err := json.Marshal(event)
					if err == nil {
						r.writeKept(encoded)
						r.writeKept([]byte{'\n'})
					}
				}
			}
		}
	}
	r.line = r.line[:0]
	r.discard = false
}

func (r *reviewOutput) writeKept(p []byte) {
	if _, err := r.w.Write(p); err == nil {
		r.keptBytes += int64(len(p))
	}
}

func compactPiMessage(line []byte) (map[string]any, bool) {
	var event struct {
		Type    string `json:"type"`
		Message struct {
			Role     string `json:"role"`
			Provider string `json:"provider,omitempty"`
			Model    string `json:"model,omitempty"`
			Thinking string `json:"thinkingLevel,omitempty"`
			Stop     string `json:"stopReason"`
			Content  []struct {
				Type string `json:"type"`
				Text string `json:"text,omitempty"`
			} `json:"content"`
			Usage json.RawMessage `json:"usage,omitempty"`
			Error string          `json:"errorMessage,omitempty"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &event) != nil || event.Type != "message_end" || event.Message.Role != "assistant" {
		return nil, false
	}
	content := []map[string]string{}
	if event.Message.Stop == "stop" {
		for _, item := range event.Message.Content {
			if item.Type == "text" {
				content = append(content, map[string]string{"type": "text", "text": item.Text})
			}
		}
	}
	message := map[string]any{
		"role":       event.Message.Role,
		"stopReason": event.Message.Stop,
		"content":    content,
	}
	if event.Message.Provider != "" {
		message["provider"] = event.Message.Provider
	}
	if event.Message.Model != "" {
		message["model"] = event.Message.Model
	}
	if event.Message.Thinking != "" {
		message["thinkingLevel"] = event.Message.Thinking
	}
	if len(event.Message.Usage) > 0 && string(event.Message.Usage) != "null" {
		message["usage"] = event.Message.Usage
	}
	if event.Message.Error != "" {
		message["errorMessage"] = event.Message.Error
	}
	return map[string]any{"type": "message_end", "message": message}, true
}
