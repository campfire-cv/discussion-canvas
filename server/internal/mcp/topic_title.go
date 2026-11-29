package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
)

// topicTitleTools take `topic` (a title) as an alternative to `topic_id`, so
// the agent can research and draw in its first step instead of waiting a model
// round trip for set_topic's id.
var topicTitleTools = []string{
	"research", "read_url", "create_viz", "generate_svg", "start_page", "generate_html", "generate_infographic", "show_image",
}

const topicArgDescription = "Topic title, instead of topic_id: an existing topic with this title is used, " +
	"otherwise a new one is created and becomes the active topic (like set_topic). " +
	"Lets you research and draw in the same step as starting a topic."

// resolveMu makes find-or-create by title atomic, so parallel calls in one
// agent step that name the same new topic share it.
var resolveMu sync.Mutex

// acceptTopicTitle wraps the named tools (those registered) so that a call
// with `topic` and no `topic_id` resolves the title to a topic id first. The
// tool's output gets `topic_id` (and `topic_created` for a new topic) so the
// model can use the id afterwards.
func acceptTopicTitle(r *Registry, getEngine func(context.Context, string) (*canvas.Engine, error), names ...string) {
	for _, name := range names {
		r.mu.RLock()
		t, ok := r.tools[name]
		r.mu.RUnlock()
		if !ok {
			continue
		}
		schema, err := withTopicArg(t.InputSchema)
		if err != nil {
			panic(fmt.Sprintf("mcp: %s schema: %v", name, err)) // static schemas; a bug
		}
		inner := t.Handler
		t.InputSchema = schema
		t.Handler = func(ctx context.Context, sessionID string, args json.RawMessage) (json.RawMessage, error) {
			var obj map[string]json.RawMessage
			if err := json.Unmarshal(args, &obj); err != nil {
				return nil, fmt.Errorf("invalid arguments: %w", err)
			}
			var topicID, title string
			_ = json.Unmarshal(obj["topic_id"], &topicID)
			_ = json.Unmarshal(obj["topic"], &title)
			topicID, title = strings.TrimSpace(topicID), strings.TrimSpace(title)
			if topicID != "" || title == "" {
				if topicID == "" {
					return nil, fmt.Errorf("invalid arguments: topic_id or topic (a title) is required")
				}
				return inner(ctx, sessionID, args)
			}

			eng, err := getEngine(ctx, sessionID)
			if err != nil {
				return nil, err
			}
			resolveMu.Lock()
			created := false
			id, found := eng.TopicIDByTitle(title)
			if !found {
				var topic canvas.Topic
				topic, err = eng.SetTopic(ctx, title, "", "")
				id, created = topic.ID, err == nil
			}
			resolveMu.Unlock()
			if err != nil {
				return nil, err
			}
			obj["topic_id"], _ = json.Marshal(id)
			delete(obj, "topic")
			resolved, _ := json.Marshal(obj)

			out, err := inner(ctx, sessionID, resolved)
			if err != nil {
				return nil, err
			}
			return addTopicToOutput(out, id, created), nil
		}
		r.Register(t)
	}
}

// withTopicArg adds the `topic` property and drops topic_id from required.
func withTopicArg(schema json.RawMessage) (json.RawMessage, error) {
	var s map[string]any
	if err := json.Unmarshal(schema, &s); err != nil {
		return nil, err
	}
	props, _ := s["properties"].(map[string]any)
	if props == nil {
		return nil, fmt.Errorf("no properties")
	}
	if _, ok := props["topic_id"]; !ok {
		return nil, fmt.Errorf("no topic_id property")
	}
	props["topic_id"] = map[string]any{"type": "string", "description": "Topic id (or pass topic instead)"}
	props["topic"] = map[string]any{"type": "string", "description": topicArgDescription}
	if req, ok := s["required"].([]any); ok {
		s["required"] = slices.DeleteFunc(req, func(v any) bool { return v == "topic_id" })
	}
	return json.Marshal(s)
}

func addTopicToOutput(out json.RawMessage, id string, created bool) json.RawMessage {
	var obj map[string]json.RawMessage
	if json.Unmarshal(out, &obj) != nil || obj == nil {
		return out
	}
	obj["topic_id"], _ = json.Marshal(id)
	if created {
		obj["topic_created"] = json.RawMessage("true")
	}
	b, err := json.Marshal(obj)
	if err != nil {
		return out
	}
	return b
}
