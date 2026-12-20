package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Host is what a pipeline needs from the plugin system. The Manager is one,
// offering everything that loaded. A View is another, offering one session the
// part of it that session is allowed.
type Host interface {
	Tools() []Tool
	PartialTools() []PartialTool
	GetTool(name string) (Tool, bool)
	DispatchEvent(ctx context.Context, event PluginEvent) ([]OutboundEvent, error)
	Skills() []Skill
	PromptSkills() []Skill
	SkillsPrompt() string
	Confirmations() *ConfirmationStore
	BindSession(sessionID string, sink SessionSink)
	UnbindSession(sessionID string)
}

// Scope narrows the plugin system for one session.
type Scope struct {
	// Plugins names the plugins this session may use. Nil means all of them;
	// an empty list means none.
	Plugins []string

	// Skills names the skills added to this session's prompt, on top of the
	// usual rule that a skill needs its plugin. Nil means all of them.
	Skills []string

	// Context is handed to a plugin with every request it gets for this
	// session, keyed by plugin name. It is how one plugin process serves many
	// accounts: the credentials travel with the call.
	Context map[string]json.RawMessage
}

func (s Scope) empty() bool {
	return s.Plugins == nil && s.Skills == nil && len(s.Context) == 0
}

// View is a Manager as one session sees it.
type View struct {
	m       *Manager
	plugins map[string]bool // nil = every plugin
	skills  map[string]bool // nil = every skill
	context map[string]json.RawMessage
}

// Scoped returns the Host a session with this scope should be given. A scope
// that restricts nothing gets the Manager itself.
func (m *Manager) Scoped(scope Scope) Host {
	if m == nil {
		return nil
	}
	if scope.empty() {
		return m
	}
	return &View{
		m:       m,
		plugins: nameSet(scope.Plugins),
		skills:  nameSet(scope.Skills),
		context: scope.Context,
	}
}

func nameSet(names []string) map[string]bool {
	if names == nil {
		return nil
	}
	set := make(map[string]bool, len(names))
	for _, name := range names {
		set[name] = true
	}
	return set
}

func (v *View) allowsPlugin(name string) bool {
	return v.plugins == nil || v.plugins[name]
}

func (v *View) allowsTool(tool Tool) bool {
	if v.plugins == nil {
		return true
	}
	return v.plugins[v.m.owner(tool.Name())]
}

func (v *View) Tools() []Tool {
	all := v.m.Tools()
	out := all[:0:0]
	for _, tool := range all {
		if v.allowsTool(tool) {
			out = append(out, tool)
		}
	}
	return out
}

func (v *View) PartialTools() []PartialTool {
	var out []PartialTool
	for _, tool := range v.m.PartialTools() {
		if v.allowsTool(tool) {
			out = append(out, tool)
		}
	}
	return out
}

// GetTool hides a tool this session was not given the same way the Manager
// hides an internal one: the model gets "unknown tool" either way.
func (v *View) GetTool(name string) (Tool, bool) {
	tool, ok := v.m.GetTool(name)
	if !ok || !v.allowsTool(tool) {
		return nil, false
	}
	return tool, true
}

func (v *View) DispatchEvent(ctx context.Context, event PluginEvent) ([]OutboundEvent, error) {
	return v.m.dispatchEvent(ctx, event, v.allowsPlugin)
}

func (v *View) Skills() []Skill { return v.m.Skills() }

func (v *View) PromptSkills() []Skill {
	var out []Skill
	for _, skill := range v.m.PromptSkills() {
		if v.skills != nil && !v.skills[skill.Name] {
			continue
		}
		if v.skillHasPlugin(skill) {
			out = append(out, skill)
		}
	}
	return out
}

// skillHasPlugin drops a skill written for plugins this session cannot use.
// A skill names plugins or tools ("gmail", "movement.forward"), as in
// Manager.skillToolsLoadedLocked.
func (v *View) skillHasPlugin(skill Skill) bool {
	if v.plugins == nil || len(skill.Plugins) == 0 {
		return true
	}
	for _, name := range skill.Plugins {
		if v.plugins[name] || v.plugins[v.m.owner(name)] {
			return true
		}
	}
	return false
}

func (v *View) SkillsPrompt() string { return skillsPrompt(v.PromptSkills()) }

func (v *View) Confirmations() *ConfirmationStore { return v.m.Confirmations() }

func (v *View) BindSession(sessionID string, sink SessionSink) {
	v.m.BindSession(sessionID, sink)
	v.m.setSessionContext(sessionID, v.context)
}

func (v *View) UnbindSession(sessionID string) {
	v.m.UnbindSession(sessionID)
}

// owner returns the plugin a tool came from. A tool registered in-process has
// no manifest and is its own owner.
func (m *Manager) owner(tool string) string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if owner, ok := m.owners[tool]; ok {
		return owner
	}
	return tool
}

func (m *Manager) setSessionContext(sessionID string, context map[string]json.RawMessage) {
	if sessionID == "" || len(context) == 0 {
		return
	}
	m.sinkMu.Lock()
	defer m.sinkMu.Unlock()
	m.sessionContext[sessionID] = context
}

// sessionContextFor is what one plugin is told about one session, or nil.
func (m *Manager) sessionContextFor(sessionID, plugin string) json.RawMessage {
	if sessionID == "" {
		return nil
	}
	m.sinkMu.RLock()
	defer m.sinkMu.RUnlock()
	return m.sessionContext[sessionID][plugin]
}

func (m *Manager) dispatchEvent(ctx context.Context, event PluginEvent, allowed func(plugin string) bool) ([]OutboundEvent, error) {
	m.mu.RLock()
	handlers := make([]EventHandler, 0, len(m.eventHandlers))
	for name, handler := range m.eventHandlers {
		if allowed != nil && !allowed(name) {
			continue
		}
		for _, eventType := range handler.Events() {
			if eventType == event.Type {
				handlers = append(handlers, handler)
				break
			}
		}
	}
	m.mu.RUnlock()

	var outputs []OutboundEvent
	var errs []error
	for _, handler := range handlers {
		out, err := handler.HandleEvent(ctx, event)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		outputs = append(outputs, out...)
	}
	return outputs, errors.Join(errs...)
}

func skillsPrompt(skills []Skill) string {
	if len(skills) == 0 {
		return ""
	}

	var b strings.Builder
	b.WriteString("\n\n--- Skills ---\n")
	for _, s := range skills {
		fmt.Fprintf(&b, "\n## Skill: %s\n", s.Name)
		if s.Description != "" {
			fmt.Fprintf(&b, "Description: %s\n", s.Description)
		}
		if len(s.Triggers) > 0 {
			fmt.Fprintf(&b, "Triggers: %s\n", strings.Join(s.Triggers, ", "))
		}
		b.WriteString(s.Content)
		b.WriteString("\n")
	}
	return b.String()
}
