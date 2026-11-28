package mcpadapter

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"testing"
)

func TestStdioInitializeListAndProbe(t *testing.T) {
	input := "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"initialize\",\"params\":{}}\n" +
		"{\"jsonrpc\":\"2.0\",\"id\":2,\"method\":\"tools/list\",\"params\":{}}\n" +
		"{\"jsonrpc\":\"2.0\",\"id\":3,\"method\":\"tools/call\",\"params\":{\"name\":\"vibes_probe\",\"arguments\":{}}}\n"
	var output bytes.Buffer
	server := NewServer(bytes.NewBufferString(input), &output, io.Discard)
	server.Nonce = "nonce-1"
	server.SessionLabel = "thread-7"
	if err := server.ServeStdio(context.Background()); err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(&output)
	var init struct {
		Result map[string]any `json:"result"`
	}
	if err := decoder.Decode(&init); err != nil {
		t.Fatal(err)
	}
	if init.Result["protocolVersion"] != protocolVersion {
		t.Fatalf("init=%#v", init.Result)
	}
	var list struct {
		Result struct {
			Tools []Tool `json:"tools"`
		} `json:"result"`
	}
	if err := decoder.Decode(&list); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range list.Result.Tools {
		names = append(names, tool.Name)
	}
	if !contains(names, "vibes_probe") || contains(names, "codemode") {
		t.Fatalf("tools=%v", names)
	}
	var call struct {
		Result CallResult `json:"result"`
	}
	if err := decoder.Decode(&call); err != nil {
		t.Fatal(err)
	}
	structured := call.Result.StructuredContent.(map[string]any)
	if structured["nonce"] != "nonce-1" || structured["session"] != "thread-7" {
		t.Fatalf("result=%#v", call.Result)
	}
}

func TestProtocolRejectsInvalidParamsAndUnknownTool(t *testing.T) {
	input := "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/call\",\"params\":{}}\n" +
		"{\"jsonrpc\":\"2.0\",\"id\":2,\"method\":\"tools/call\",\"params\":{\"name\":\"missing\",\"arguments\":{}}}\n"
	var output bytes.Buffer
	if err := NewServer(bytes.NewBufferString(input), &output, io.Discard).ServeStdio(context.Background()); err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(&output)
	for i := 0; i < 2; i++ {
		var r response
		if err := decoder.Decode(&r); err != nil {
			t.Fatal(err)
		}
		if r.Error == nil {
			t.Fatalf("response=%#v", r)
		}
	}
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
