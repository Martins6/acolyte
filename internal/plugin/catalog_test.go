package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestCatalogDefaults(t *testing.T) {
	reg := NewRegistry(Options{Version: "v1.2.3", Workspace: "/tmp/ws"})
	c := reg.Catalog()

	if c.Protocol != BridgeProtocolVersion {
		t.Fatalf("protocol = %d, want %d", c.Protocol, BridgeProtocolVersion)
	}
	if c.Namespace.Name != Namespace {
		t.Fatalf("namespace = %q, want %q", c.Namespace.Name, Namespace)
	}
	if c.Revision == "" {
		t.Fatal("catalog revision is empty")
	}
	if len(c.Tools) != 1 || c.Tools[0].Name != "status" {
		t.Fatalf("tools = %+v, want status", c.Tools)
	}
	if !c.Tools[0].Codemode || !c.Tools[0].Idempotent {
		t.Fatalf("status tool flags = codemode:%v idempotent:%v, want both true", c.Tools[0].Codemode, c.Tools[0].Idempotent)
	}
	if len(c.Commands) != 1 || c.Commands[0].Name != "acolyte" {
		t.Fatalf("commands = %+v, want acolyte", c.Commands)
	}
	if len(c.Skills) != 1 || c.Skills[0].ID != "acolyte-overview" || c.Skills[0].Content == "" {
		t.Fatalf("skills = %+v, want acolyte-overview with content", c.Skills)
	}
	if c.Revision != reg.Catalog().Revision {
		t.Fatal("catalog revision is not stable")
	}
}

func TestStatusTool(t *testing.T) {
	reg := NewRegistry(Options{Version: "v9.9.9", Workspace: "/tmp/ws"})
	out, err := reg.CallTool(context.Background(), "status", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	res, ok := out.(ToolResult)
	if !ok {
		t.Fatalf("result type = %T, want ToolResult", out)
	}
	for _, want := range []string{`"version": "v9.9.9"`, `"workspace": "/tmp/ws"`, `"protocol": 1`} {
		if !strings.Contains(res.Content, want) {
			t.Fatalf("status content missing %q:\n%s", want, res.Content)
		}
	}
	if res.Metadata["protocol"] != BridgeProtocolVersion {
		t.Fatalf("metadata protocol = %v", res.Metadata["protocol"])
	}
}

func TestCommandTransformsText(t *testing.T) {
	reg := NewRegistry(Options{Version: "v1", Workspace: "/ws"})
	out, err := reg.CallCommand(context.Background(), "acolyte", json.RawMessage(`{"text":"check my board"}`))
	if err != nil {
		t.Fatalf("CallCommand: %v", err)
	}
	res, ok := out.(CommandResult)
	if !ok {
		t.Fatalf("result type = %T, want CommandResult", out)
	}
	if !strings.Contains(res.Text, "check my board") || !strings.Contains(res.Text, "acolyte_*") {
		t.Fatalf("unexpected command text: %q", res.Text)
	}

	empty, err := reg.CallCommand(context.Background(), "acolyte", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("CallCommand empty: %v", err)
	}
	if got := empty.(CommandResult).Text; !strings.Contains(got, "acolyte_status") {
		t.Fatalf("empty command text = %q, want status hint", got)
	}
}

func TestRegisterAndRevisionChange(t *testing.T) {
	reg := NewRegistry(Options{Version: "v1", Workspace: "/ws"})
	before := reg.Catalog().Revision

	err := reg.RegisterTool(ToolDescriptor{
		Name:        "echo",
		Description: "Echo input",
		Input:       map[string]any{"type": "object"},
		Codemode:    false,
	}, func(ctx context.Context, input json.RawMessage) (any, error) {
		return ToolResult{Content: string(input)}, nil
	})
	if err != nil {
		t.Fatalf("RegisterTool: %v", err)
	}
	after := reg.Catalog().Revision
	if before == after {
		t.Fatal("catalog revision did not change after registering a tool")
	}
	out, err := reg.CallTool(context.Background(), "echo", json.RawMessage(`{"x":1}`))
	if err != nil {
		t.Fatalf("CallTool echo: %v", err)
	}
	if out.(ToolResult).Content != `{"x":1}` {
		t.Fatalf("echo content = %q", out.(ToolResult).Content)
	}

	if err := reg.RegisterTool(ToolDescriptor{Name: "echo", Input: map[string]any{}}, func(ctx context.Context, input json.RawMessage) (any, error) { return nil, nil }); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("duplicate RegisterTool = %v, want ErrDuplicate", err)
	}
	if err := reg.RegisterTool(ToolDescriptor{Name: "no-input"}, func(ctx context.Context, input json.RawMessage) (any, error) { return nil, nil }); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("nil schema RegisterTool = %v, want ErrInvalidInput", err)
	}
	if err := reg.RegisterTool(ToolDescriptor{Name: "no-handler", Input: map[string]any{}}, nil); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("nil handler RegisterTool = %v, want ErrInvalidInput", err)
	}
}

func TestUnknownToolAndCommand(t *testing.T) {
	reg := NewRegistry(Options{Version: "v1", Workspace: "/ws"})
	if _, err := reg.CallTool(context.Background(), "nope", json.RawMessage(`{}`)); !errors.Is(err, ErrToolNotFound) {
		t.Fatalf("unknown tool error = %v, want ErrToolNotFound", err)
	}
	if _, err := reg.CallCommand(context.Background(), "nope", json.RawMessage(`{}`)); !errors.Is(err, ErrCommandNotFound) {
		t.Fatalf("unknown command error = %v, want ErrCommandNotFound", err)
	}
}

func TestStatusCallback(t *testing.T) {
	reg := NewRegistry(Options{
		Version:   "v1",
		Workspace: "/ws",
		Status: func(ctx context.Context) (Status, error) {
			return Status{Version: "custom", Workspace: "/custom", Protocol: 9}, nil
		},
	})
	out, err := reg.CallTool(context.Background(), "status", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if !strings.Contains(out.(ToolResult).Content, `"custom"`) {
		t.Fatalf("status callback not used:\n%s", out.(ToolResult).Content)
	}
}
