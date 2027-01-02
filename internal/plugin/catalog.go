// Package plugin defines the Acolyte tool/command/skill catalog served to the
// OpenCode plugin bridge. The catalog is the single source of truth shared by
// the Go sidecar and the thin TypeScript plugin.
package plugin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
)

const (
	// BridgeProtocolVersion is the wire protocol version spoken by the
	// bridge HTTP API. It is independent of the binary version.
	BridgeProtocolVersion = 1

	// Namespace is the OpenCode tool namespace for Acolyte tools.
	Namespace = "acolyte"

	// NamespaceDescription is shown to the model for the tool namespace.
	NamespaceDescription = "Acolyte agent capabilities (workspace status, and module tools)"

	// DefaultMaxBodyBytes caps a single tool or command request body.
	DefaultMaxBodyBytes = 1 << 20
)

var (
	// ErrToolNotFound is returned when a requested tool name is not in the catalog.
	ErrToolNotFound = errors.New("plugin: tool not found")
	// ErrCommandNotFound is returned when a requested command name is not in the catalog.
	ErrCommandNotFound = errors.New("plugin: command not found")
	// ErrInvalidInput is returned when a handler rejects the request body.
	ErrInvalidInput = errors.New("plugin: invalid input")
	// ErrDuplicate is returned when registering a name that already exists.
	ErrDuplicate = errors.New("plugin: duplicate registration")
)

// ToolDescriptor describes one catalog tool. Name is the short name; OpenCode
// exposes it under the Acolyte namespace (e.g. acolyte_status).
type ToolDescriptor struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Input       map[string]any `json:"input"`
	Codemode    bool           `json:"codemode"`
	Idempotent  bool           `json:"idempotent"`
}

// CommandDescriptor describes one slash command handled by the plugin.
type CommandDescriptor struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

// SkillDescriptor describes one skill registered by the plugin.
type SkillDescriptor struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Content     string `json:"content"`
	AutoInvoke  bool   `json:"autoinvoke,omitempty"`
}

// NamespaceDescriptor is the tool namespace metadata.
type NamespaceDescriptor struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

// Catalog is the response of GET /v1/catalog. Revision changes whenever the
// catalog contents change; the plugin uses it to decide when to reload.
type Catalog struct {
	Protocol  int                 `json:"protocol"`
	Revision  string              `json:"revision"`
	Namespace NamespaceDescriptor `json:"namespace"`
	Tools     []ToolDescriptor    `json:"tools"`
	Commands  []CommandDescriptor `json:"commands"`
	Skills    []SkillDescriptor   `json:"skills"`
}

// ToolResult is the shape returned by tool handlers, matching OpenCode's
// Tool.Result ({content, metadata}) so the plugin can forward it unchanged.
type ToolResult struct {
	Content  string         `json:"content"`
	Metadata map[string]any `json:"metadata,omitempty"`
}

// CommandResult is the shape returned by command handlers. The plugin sends
// Text to the session as the command's prompt.
type CommandResult struct {
	Text string `json:"text"`
}

// Handler executes one catalog tool or command.
type Handler func(ctx context.Context, input json.RawMessage) (any, error)

// Status is the sidecar status reported by the acolyte_status tool.
type Status struct {
	Version         string `json:"version"`
	Workspace       string `json:"workspace"`
	Protocol        int    `json:"protocol"`
	CatalogRevision string `json:"catalogRevision"`
}

// Options configures the built-in catalog entries.
type Options struct {
	Version   string
	Workspace string
	Status    func(ctx context.Context) (Status, error)
}

type entry struct {
	tool    ToolDescriptor
	command CommandDescriptor
	skill   SkillDescriptor
	handler Handler
}

// Registry holds the catalog and the handlers that execute it.
type Registry struct {
	mu       sync.RWMutex
	opts     Options
	tools    map[string]entry
	commands map[string]entry
	skills   map[string]entry
	order    map[string][]string
}

// NewRegistry builds the default Acolyte catalog.
func NewRegistry(opts Options) *Registry {
	r := &Registry{
		opts:     opts,
		tools:    map[string]entry{},
		commands: map[string]entry{},
		skills:   map[string]entry{},
		order:    map[string][]string{},
	}
	r.registerDefaults()
	return r
}

func (r *Registry) registerDefaults() {
	r.mustRegisterTool(ToolDescriptor{
		Name:        "status",
		Description: "Show Acolyte sidecar status for this workspace (version, workspace path, bridge protocol, catalog revision).",
		Input: map[string]any{
			"type":                 "object",
			"properties":           map[string]any{},
			"additionalProperties": false,
		},
		Codemode:   true,
		Idempotent: true,
	}, func(ctx context.Context, input json.RawMessage) (any, error) {
		var args map[string]any
		if err := decodeInput(input, &args); err != nil {
			return nil, err
		}
		status := Status{
			Version:         r.opts.Version,
			Workspace:       r.opts.Workspace,
			Protocol:        BridgeProtocolVersion,
			CatalogRevision: r.Catalog().Revision,
		}
		var err error
		if r.opts.Status != nil {
			status, err = r.opts.Status(ctx)
			if err != nil {
				return nil, err
			}
		}
		body, err := json.MarshalIndent(status, "", "  ")
		if err != nil {
			return nil, err
		}
		return ToolResult{Content: string(body), Metadata: map[string]any{"protocol": status.Protocol}}, nil
	})

	r.mustRegisterCommand(CommandDescriptor{
		Name:        "acolyte",
		Description: "Send a prompt to the agent with Acolyte tools available",
	}, func(ctx context.Context, input json.RawMessage) (any, error) {
		var req struct {
			SessionID string `json:"sessionID"`
			Text      string `json:"text"`
			Delivery  string `json:"delivery"`
		}
		if err := decodeInput(input, &req); err != nil {
			return nil, err
		}
		text := strings.TrimSpace(req.Text)
		if text == "" {
			text = "Show the current Acolyte status using the acolyte_status tool."
		} else {
			text = "Acolyte is active in this workspace. Use the acolyte_* tools when relevant.\n\n" + text
		}
		return CommandResult{Text: text}, nil
	})

	r.mustRegisterSkill(SkillDescriptor{
		ID:          "acolyte-overview",
		Name:        "Acolyte",
		Description: "Acolyte agent capabilities in this workspace (status, modules, tools)",
		Content:     overviewSkillContent,
	})
}

const overviewSkillContent = `# Acolyte

This workspace is managed by Acolyte and exposes its capabilities through OpenCode tools in the ` + "`acolyte`" + ` namespace.

- Call ` + "`acolyte_status`" + ` to inspect the running Acolyte sidecar for this workspace.
- Acolyte tools are named ` + "`acolyte_<tool>`" + ` and are available directly in tool calls and Code Mode.

Module surfaces (persona, external communication, internal communication) are registered by their own slices. Prefer these tools over shelling out to the ` + "`acolyte`" + ` CLI.
`

// RegisterTool adds a tool to the catalog. It fails if the name is empty,
// already registered, or the input schema is missing.
func (r *Registry) RegisterTool(def ToolDescriptor, fn Handler) error {
	if strings.TrimSpace(def.Name) == "" {
		return fmt.Errorf("%w: empty tool name", ErrInvalidInput)
	}
	if def.Input == nil {
		return fmt.Errorf("%w: tool %s has no input schema", ErrInvalidInput, def.Name)
	}
	if fn == nil {
		return fmt.Errorf("%w: tool %s has no handler", ErrInvalidInput, def.Name)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.tools[def.Name]; ok {
		return fmt.Errorf("%w: tool %s", ErrDuplicate, def.Name)
	}
	r.tools[def.Name] = entry{tool: def, handler: fn}
	r.order["tools"] = append(r.order["tools"], def.Name)
	return nil
}

// RegisterCommand adds a command to the catalog.
func (r *Registry) RegisterCommand(def CommandDescriptor, fn Handler) error {
	if strings.TrimSpace(def.Name) == "" {
		return fmt.Errorf("%w: empty command name", ErrInvalidInput)
	}
	if fn == nil {
		return fmt.Errorf("%w: command %s has no handler", ErrInvalidInput, def.Name)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.commands[def.Name]; ok {
		return fmt.Errorf("%w: command %s", ErrDuplicate, def.Name)
	}
	r.commands[def.Name] = entry{command: def, handler: fn}
	r.order["commands"] = append(r.order["commands"], def.Name)
	return nil
}

// RegisterSkill adds a skill to the catalog.
func (r *Registry) RegisterSkill(def SkillDescriptor) error {
	if strings.TrimSpace(def.ID) == "" || strings.TrimSpace(def.Content) == "" {
		return fmt.Errorf("%w: skill requires id and content", ErrInvalidInput)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.skills[def.ID]; ok {
		return fmt.Errorf("%w: skill %s", ErrDuplicate, def.ID)
	}
	r.skills[def.ID] = entry{skill: def}
	r.order["skills"] = append(r.order["skills"], def.ID)
	return nil
}

func (r *Registry) mustRegisterTool(def ToolDescriptor, fn Handler) {
	if err := r.RegisterTool(def, fn); err != nil {
		panic(err)
	}
}

func (r *Registry) mustRegisterCommand(def CommandDescriptor, fn Handler) {
	if err := r.RegisterCommand(def, fn); err != nil {
		panic(err)
	}
}

func (r *Registry) mustRegisterSkill(def SkillDescriptor) {
	if err := r.RegisterSkill(def); err != nil {
		panic(err)
	}
}

// Catalog returns a snapshot of the current catalog with its content revision.
func (r *Registry) Catalog() Catalog {
	r.mu.RLock()
	defer r.mu.RUnlock()

	c := Catalog{
		Protocol:  BridgeProtocolVersion,
		Namespace: NamespaceDescriptor{Name: Namespace, Description: NamespaceDescription},
		Tools:     make([]ToolDescriptor, 0, len(r.tools)),
		Commands:  make([]CommandDescriptor, 0, len(r.commands)),
		Skills:    make([]SkillDescriptor, 0, len(r.skills)),
	}
	for _, name := range r.order["tools"] {
		c.Tools = append(c.Tools, r.tools[name].tool)
	}
	for _, name := range r.order["commands"] {
		c.Commands = append(c.Commands, r.commands[name].command)
	}
	for _, id := range r.order["skills"] {
		c.Skills = append(c.Skills, r.skills[id].skill)
	}
	sort.Slice(c.Tools, func(i, j int) bool { return c.Tools[i].Name < c.Tools[j].Name })
	sort.Slice(c.Commands, func(i, j int) bool { return c.Commands[i].Name < c.Commands[j].Name })
	sort.Slice(c.Skills, func(i, j int) bool { return c.Skills[i].ID < c.Skills[j].ID })
	c.Revision = catalogRevision(c)
	return c
}

func catalogRevision(c Catalog) string {
	payload, err := json.Marshal(struct {
		Protocol  int                 `json:"protocol"`
		Namespace NamespaceDescriptor `json:"namespace"`
		Tools     []ToolDescriptor    `json:"tools"`
		Commands  []CommandDescriptor `json:"commands"`
		Skills    []SkillDescriptor   `json:"skills"`
	}{c.Protocol, c.Namespace, c.Tools, c.Commands, c.Skills})
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:8])
}

// CallTool executes a catalog tool by short name.
func (r *Registry) CallTool(ctx context.Context, name string, input json.RawMessage) (any, error) {
	r.mu.RLock()
	e, ok := r.tools[name]
	r.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrToolNotFound, name)
	}
	return e.handler(ctx, input)
}

// CallCommand executes a catalog command by name.
func (r *Registry) CallCommand(ctx context.Context, name string, input json.RawMessage) (any, error) {
	r.mu.RLock()
	e, ok := r.commands[name]
	r.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrCommandNotFound, name)
	}
	return e.handler(ctx, input)
}

func decodeInput(raw json.RawMessage, target any) error {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		trimmed = "{}"
	}
	if err := json.Unmarshal([]byte(trimmed), target); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	return nil
}
