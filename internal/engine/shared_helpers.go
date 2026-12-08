package engine

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
)

func decodeStrict(data []byte, value any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return err
	}
	if decoder.Decode(new(any)) != io.EOF {
		return errors.New("trailing JSON")
	}
	return nil
}

func nulSeparatedNames(data []byte) []string {
	return strings.Split(string(data), "\x00")
}

func addTokens(usage *TokenUsage, input, output, cached, cacheWrite, total int) {
	usage.InputTokens += input
	usage.OutputTokens += output
	usage.CachedInputTokens += cached
	usage.CacheWriteTokens += cacheWrite
	usage.Tokens += total
}
