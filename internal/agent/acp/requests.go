package acp

import (
	"encoding/json"
	"fmt"
)

func (p *Provider) handleClientRequest(idRaw json.RawMessage, msg map[string]json.RawMessage) {
	var id interface{}
	if err := json.Unmarshal(idRaw, &id); err != nil {
		return
	}
	var method string
	_ = json.Unmarshal(msg["method"], &method)
	var params map[string]interface{}
	if raw, ok := msg["params"]; ok && len(raw) > 0 {
		_ = json.Unmarshal(raw, &params)
	}
	if params == nil {
		params = map[string]interface{}{}
	}

	if method == "session/request_permission" && !p.acceptsClientServiceRequests() {
		p.sendErrorResponse(id, -32001, "permission request is stale or the turn is no longer active")
		return
	}

	switch method {
	case "fs/read_text_file":
		result, err := p.readTextFile(params)
		if err != nil {
			p.sendErrorResponse(id, -32000, err.Error())
			return
		}
		p.sendResultResponse(id, result)
	case "session/request_permission":
		result, err := p.requestPermission(params)
		if err != nil && result == nil {
			p.sendErrorResponse(id, -32000, err.Error())
			return
		}
		p.sendResultResponse(id, result)
	case "fs/write_text_file":
		if !p.cfg.FSWriteTextEnabled {
			p.sendErrorResponse(id, -32601, fmt.Sprintf("%s is not implemented by Vibes", method))
			return
		}
		result, err := p.writeTextFile(params, jsonRPCIDString(id))
		if err != nil {
			p.sendErrorResponse(id, -32000, err.Error())
			return
		}
		p.sendResultResponse(id, result)
	case "terminal/create", "terminal/output", "terminal/kill":
		p.sendErrorResponse(id, -32601, fmt.Sprintf("%s is not implemented by Vibes", method))
	default:
		p.sendErrorResponse(id, -32601, fmt.Sprintf("method not found: %s", method))
	}
}

func jsonRPCIDString(id interface{}) string {
	switch v := id.(type) {
	case string:
		return v
	case float64:
		return fmt.Sprintf("%.0f", v)
	case int:
		return fmt.Sprintf("%d", v)
	case int64:
		return fmt.Sprintf("%d", v)
	default:
		return fmt.Sprintf("%v", id)
	}
}

func (p *Provider) acceptsClientServiceRequests() bool {
	p.turnMu.Lock()
	completed := p.completedTurn
	p.turnMu.Unlock()
	select {
	case <-p.done:
		return false
	default:
		return !completed
	}
}

func (p *Provider) sendResultResponse(id interface{}, result interface{}) {
	resp := map[string]interface{}{
		"jsonrpc": "2.0",
		"id":      id,
		"result":  result,
	}
	p.writeJSON(resp)
}

func (p *Provider) sendErrorResponse(id interface{}, code int, message string) {
	resp := map[string]interface{}{
		"jsonrpc": "2.0",
		"id":      id,
		"error": map[string]interface{}{
			"code":    code,
			"message": message,
		},
	}
	p.writeJSON(resp)
}

func (p *Provider) writeJSON(msg map[string]interface{}) {
	if p.writer == nil {
		return
	}
	select {
	case <-p.done:
		return
	default:
	}
	data, _ := json.Marshal(msg)
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	_, _ = p.writer.Write(append(data, '\n'))
}
