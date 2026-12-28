package router

import (
	"crypto/subtle"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"

	"sun-panel/global"

	"github.com/gin-gonic/gin"
)

// MCP (Model Context Protocol) server, stateless Streamable HTTP.
// Token comes from env SUN_PANEL_MCP_TOKEN or conf.ini [mcp] token.
const (
	mcpProtocolVersion = "2025-06-18"
	mcpMaxBody         = 1 << 20
)

type mcpRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type mcpResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *mcpRPCError    `json:"error,omitempty"`
}

type mcpRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func mcpToken() string {
	if t := os.Getenv("SUN_PANEL_MCP_TOKEN"); t != "" {
		return t
	}
	if global.Config != nil {
		if t := global.Config.GetValueString("mcp", "token"); t != "" {
			return t
		}
	}
	return ""
}

func mcpAuthorized(c *gin.Context) bool {
	token := mcpToken()
	if token == "" {
		return false
	}
	h := c.GetHeader("Authorization")
	if len(h) < 8 || !strings.EqualFold(h[:7], "Bearer ") {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(strings.TrimSpace(h[7:])), []byte(token)) == 1
}

// MCPHandler serves the /mcp endpoint.
func MCPHandler(c *gin.Context) {
	if mcpToken() == "" {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "MCP disabled: set SUN_PANEL_MCP_TOKEN or conf.ini [mcp] token"})
		return
	}
	if !mcpAuthorized(c) {
		c.Header("WWW-Authenticate", "Bearer")
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	if c.Request.Method != http.MethodPost {
		c.Header("Allow", "POST")
		c.JSON(http.StatusMethodNotAllowed, gin.H{"error": "method not allowed"})
		return
	}

	body, err := io.ReadAll(io.LimitReader(c.Request.Body, mcpMaxBody))
	if err != nil {
		mcpWriteError(c, nil, -32700, "parse error")
		return
	}
	var req mcpRequest
	if err := json.Unmarshal(body, &req); err != nil {
		mcpWriteError(c, nil, -32700, "parse error")
		return
	}
	if req.JSONRPC != "2.0" || req.Method == "" {
		mcpWriteError(c, req.ID, -32600, "invalid request")
		return
	}
	// Notifications carry no id.
	if len(req.ID) == 0 || string(req.ID) == "null" {
		c.Status(http.StatusAccepted)
		return
	}

	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &p)
		pv := mcpProtocolVersion
		switch p.ProtocolVersion {
		case "2024-11-05", "2025-03-26", "2025-06-18":
			pv = p.ProtocolVersion
		}
		mcpWriteResult(c, req.ID, map[string]any{
			"protocolVersion": pv,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      map[string]any{"name": "sun-panel", "version": "1.7.0-fork"},
		})
	case "ping":
		mcpWriteResult(c, req.ID, map[string]any{})
	case "tools/list":
		mcpWriteResult(c, req.ID, map[string]any{"tools": mcpToolDefs()})
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil || p.Name == "" {
			mcpWriteError(c, req.ID, -32602, "invalid params")
			return
		}
		tool := findMCPTool(p.Name)
		if tool == nil {
			mcpWriteError(c, req.ID, -32602, "unknown tool: "+p.Name)
			return
		}
		res, err := tool.handler(c.Request.Context(), p.Arguments)
		if err != nil {
			mcpWriteResult(c, req.ID, map[string]any{
				"content": []any{map[string]any{"type": "text", "text": err.Error()}},
				"isError": true,
			})
			return
		}
		out, _ := json.Marshal(res)
		mcpWriteResult(c, req.ID, map[string]any{
			"content": []any{map[string]any{"type": "text", "text": string(out)}},
			"isError": false,
		})
	default:
		mcpWriteError(c, req.ID, -32601, "method not found: "+req.Method)
	}
}

func mcpWriteResult(c *gin.Context, id json.RawMessage, result any) {
	b, _ := json.Marshal(mcpResponse{JSONRPC: "2.0", ID: id, Result: result})
	c.Data(http.StatusOK, "application/json; charset=utf-8", b)
}

func mcpWriteError(c *gin.Context, id json.RawMessage, code int, msg string) {
	b, _ := json.Marshal(mcpResponse{JSONRPC: "2.0", ID: id, Error: &mcpRPCError{Code: code, Message: msg}})
	c.Data(http.StatusOK, "application/json; charset=utf-8", b)
}
