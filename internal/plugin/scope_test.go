package plugin

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// eventTool counts the events it is sent, so a test can see who was told.
type eventTool struct {
	fakeTool
	got *int
}

func (e eventTool) Events() []string { return []string{"call.ended"} }
func (e eventTool) HandleEvent(context.Context, PluginEvent) ([]OutboundEvent, error) {
	*e.got++
	return nil, nil
}

func scopedManager() *Manager {
	m := NewManager("")
	m.register(fakeTool{name: "calendar.book"}, "calendar")
	m.register(fakeTool{name: "calendar.cancel"}, "calendar")
	m.register(fakeTool{name: "sms.send"}, "sms")
	m.loaded["calendar"], m.loaded["sms"] = true, true
	m.skills = []Skill{
		{Name: "booking", Plugins: []string{"calendar"}, Content: "Book things."},
		{Name: "texting", Plugins: []string{"sms.send"}, Content: "Text things."},
		{Name: "manners", Content: "Be polite."},
	}
	return m
}

func toolNames(tools []Tool) string {
	names := make([]string, 0, len(tools))
	for _, tool := range tools {
		names = append(names, tool.Name())
	}
	return joinSorted(names)
}

func skillNames(skills []Skill) string {
	names := make([]string, 0, len(skills))
	for _, skill := range skills {
		names = append(names, skill.Name)
	}
	return joinSorted(names)
}

func joinSorted(names []string) string {
	for i := range names {
		for j := i + 1; j < len(names); j++ {
			if names[j] < names[i] {
				names[i], names[j] = names[j], names[i]
			}
		}
	}
	return strings.Join(names, ",")
}

func TestUnrestrictedScopeIsTheManagerItself(t *testing.T) {
	m := scopedManager()
	if host := m.Scoped(Scope{}); host != Host(m) {
		t.Fatal("an empty scope should cost nothing: want the manager back")
	}
}

func TestScopeOffersOnlyTheNamedPluginsTools(t *testing.T) {
	m := scopedManager()
	view := m.Scoped(Scope{Plugins: []string{"calendar"}})

	if got := toolNames(view.Tools()); got != "calendar.book,calendar.cancel" {
		t.Fatalf("tools = %q, want the calendar's two", got)
	}
	if _, ok := view.GetTool("sms.send"); ok {
		t.Fatal("a tool outside the scope was reachable by name")
	}
	if _, ok := view.GetTool("calendar.book"); !ok {
		t.Fatal("a tool inside the scope was not reachable")
	}
}

func TestEmptyPluginListMeansNoTools(t *testing.T) {
	m := scopedManager()
	view := m.Scoped(Scope{Plugins: []string{}})
	if got := view.Tools(); len(got) != 0 {
		t.Fatalf("tools = %q, want none", toolNames(got))
	}
}

func TestScopeDropsSkillsWrittenForOtherPlugins(t *testing.T) {
	m := scopedManager()
	view := m.Scoped(Scope{Plugins: []string{"calendar"}})

	// "manners" names no plugin, so it is plain behaviour and stays.
	if got := skillNames(view.PromptSkills()); got != "booking,manners" {
		t.Fatalf("skills = %q, want booking,manners", got)
	}
	prompt := view.SkillsPrompt()
	if !strings.Contains(prompt, "Book things.") || strings.Contains(prompt, "Text things.") {
		t.Fatalf("prompt does not match the scoped skills:\n%s", prompt)
	}
}

func TestScopeFindsASkillThatNamesATool(t *testing.T) {
	m := scopedManager()
	view := m.Scoped(Scope{Plugins: []string{"sms"}})
	if got := skillNames(view.PromptSkills()); got != "manners,texting" {
		t.Fatalf("skills = %q, want manners,texting", got)
	}
}

func TestSkillListNarrowsFurther(t *testing.T) {
	m := scopedManager()
	view := m.Scoped(Scope{Skills: []string{"booking"}})
	if got := skillNames(view.PromptSkills()); got != "booking" {
		t.Fatalf("skills = %q, want booking only", got)
	}
	// The plugins were not restricted, so every tool is still there.
	if got := len(view.Tools()); got != 3 {
		t.Fatalf("tools = %d, want all 3", got)
	}
}

func TestScopeKeepsEventsFromPluginsOutsideIt(t *testing.T) {
	m := NewManager("")
	var calendar, sms int
	m.RegisterTool(eventTool{fakeTool{name: "calendar"}, &calendar})
	m.RegisterTool(eventTool{fakeTool{name: "sms"}, &sms})

	view := m.Scoped(Scope{Plugins: []string{"calendar"}})
	if _, err := view.DispatchEvent(context.Background(), PluginEvent{Type: "call.ended"}); err != nil {
		t.Fatal(err)
	}
	if calendar != 1 || sms != 0 {
		t.Fatalf("calendar got %d events and sms got %d, want 1 and 0", calendar, sms)
	}

	if _, err := m.DispatchEvent(context.Background(), PluginEvent{Type: "call.ended"}); err != nil {
		t.Fatal(err)
	}
	if calendar != 2 || sms != 1 {
		t.Fatalf("unscoped dispatch reached calendar %d and sms %d times, want 2 and 1", calendar, sms)
	}
}

type nullSink struct{}

func (nullSink) Emit(context.Context, Emission) error { return nil }
func (nullSink) Complete(context.Context, CompletionRequest) (string, error) {
	return "", nil
}
func (nullSink) Capture(context.Context, string) (json.RawMessage, error) { return nil, nil }
func (nullSink) Search(context.Context, string, int) ([]string, error)    { return nil, nil }

func TestSessionContextIsPerSessionAndPerPlugin(t *testing.T) {
	m := scopedManager()
	acme := m.Scoped(Scope{Context: map[string]json.RawMessage{"calendar": json.RawMessage(`{"account":"acme"}`)}})
	globex := m.Scoped(Scope{Context: map[string]json.RawMessage{"calendar": json.RawMessage(`{"account":"globex"}`)}})

	acme.BindSession("call-a", nullSink{})
	globex.BindSession("call-b", nullSink{})
	m.BindSession("call-c", nullSink{})

	lookup := m.callbacks().SessionContext
	if got := string(lookup("call-a", "calendar")); got != `{"account":"acme"}` {
		t.Fatalf("call-a calendar context = %s", got)
	}
	if got := string(lookup("call-b", "calendar")); got != `{"account":"globex"}` {
		t.Fatalf("call-b calendar context = %s", got)
	}
	if got := lookup("call-a", "sms"); got != nil {
		t.Fatalf("sms was handed the calendar's context: %s", got)
	}
	if got := lookup("call-c", "calendar"); got != nil {
		t.Fatalf("an unscoped session has a context: %s", got)
	}

	acme.UnbindSession("call-a")
	if got := lookup("call-a", "calendar"); got != nil {
		t.Fatalf("context outlived its session: %s", got)
	}
}

func TestRequestCarriesContextOnlyWhenThereIsOne(t *testing.T) {
	with, _ := json.Marshal(JSONRPCRequest{Method: "execute", Context: json.RawMessage(`{"account":"acme"}`)})
	if !strings.Contains(string(with), `"context":{"account":"acme"}`) {
		t.Fatalf("context missing from the request: %s", with)
	}
	without, _ := json.Marshal(JSONRPCRequest{Method: "execute"})
	if strings.Contains(string(without), "context") {
		t.Fatalf("a request with no context should look as it always did: %s", without)
	}
}
