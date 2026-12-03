package page_test

import (
	"context"
	"encoding/json"
)

type captured struct {
	size int
	body string
}

func (c *captured) Call(_ context.Context, _ string, params any) (json.RawMessage, error) {
	raw := params.(map[string]any)["payload"].(json.RawMessage)
	c.size, c.body = len(raw), string(raw)
	return nil, nil
}
