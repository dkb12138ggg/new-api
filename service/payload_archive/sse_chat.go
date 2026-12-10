package payload_archive

import (
	"maps"
	"slices"
	"strings"

	"github.com/QuantumNous/new-api/common"
)

type chatArchive struct {
	fields  map[string]any
	choices map[int]*archivedChatChoice
}

type archivedChatChoice struct {
	Message      map[string]any                 `json:"message"`
	FinishReason *string                        `json:"finish_reason"`
	Logprobs     map[string][]common.RawMessage `json:"logprobs"`
	Index        int                            `json:"index"`
	text         map[string]*strings.Builder
	toolCalls    map[int]*archivedChatToolCall
	functionCall *archivedChatFunctionCall
}

type archivedChatToolCall struct {
	ID       string                    `json:"id"`
	Type     string                    `json:"type"`
	Function *archivedChatFunctionCall `json:"function,omitempty"`
}

type archivedChatFunctionCall struct {
	name, arguments strings.Builder
}

type chatFunctionDelta struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

func (f *archivedChatFunctionCall) add(delta chatFunctionDelta) {
	f.name.WriteString(delta.Name)
	f.arguments.WriteString(delta.Arguments)
}

func (f *archivedChatFunctionCall) MarshalJSON() ([]byte, error) {
	return common.Marshal(chatFunctionDelta{Name: f.name.String(), Arguments: f.arguments.String()})
}

func (a *chatArchive) addChunk(_ string, payload string) error {
	var fields map[string]common.RawMessage
	if err := common.UnmarshalJsonStr(payload, &fields); err != nil {
		return errUnmergeableSSE
	}
	if value := fields["error"]; value != nil && common.GetJsonType(value) != "null" {
		return errUnmergeableSSE
	}
	object := common.JsonRawMessageToString(fields["object"])
	if object != "" && object != "chat.completion.chunk" {
		return errUnmergeableSSE
	}
	var choices []struct {
		Index        *int                           `json:"index"`
		Delta        map[string]common.RawMessage   `json:"delta"`
		FinishReason *string                        `json:"finish_reason"`
		Logprobs     map[string][]common.RawMessage `json:"logprobs"`
	}
	if common.GetJsonType(fields["choices"]) != "array" || common.Unmarshal(fields["choices"], &choices) != nil {
		return errUnmergeableSSE
	}
	if a.fields == nil {
		a.fields = make(map[string]any)
		a.choices = make(map[int]*archivedChatChoice)
	}
	for key, value := range fields {
		switch key {
		case "choices", "object", "obfuscation":
			continue
		case "id", "model", "system_fingerprint", "service_tier":
			if common.JsonRawMessageToString(value) == "" {
				continue
			}
		}
		if common.GetJsonType(value) != "null" {
			a.fields[key] = value
		}
	}
	for position, chunk := range choices {
		if chunk.Delta == nil && (object == "" || chunk.FinishReason == nil) {
			return errUnmergeableSSE
		}
		index := position
		if chunk.Index != nil {
			index = *chunk.Index
		}
		if index < 0 {
			return errUnmergeableSSE
		}
		choice := a.choices[index]
		if choice == nil {
			choice = &archivedChatChoice{Index: index, Message: map[string]any{"role": "assistant", "content": nil}}
			a.choices[index] = choice
		}
		if chunk.FinishReason != nil && *chunk.FinishReason != "" {
			choice.FinishReason = chunk.FinishReason
		}
		if chunk.Logprobs != nil {
			if choice.Logprobs == nil {
				choice.Logprobs = make(map[string][]common.RawMessage)
			}
			for key, items := range chunk.Logprobs {
				choice.Logprobs[key] = append(choice.Logprobs[key], items...)
			}
		}
		if err := choice.addDelta(chunk.Delta); err != nil {
			return err
		}
	}
	return nil
}

func (c *archivedChatChoice) addDelta(delta map[string]common.RawMessage) error {
	for key, value := range delta {
		kind := common.GetJsonType(value)
		if kind == "null" {
			continue
		}
		switch key {
		case "content", "refusal", "reasoning", "reasoning_content":
			if kind != "string" {
				return errUnmergeableSSE
			}
			if c.text == nil {
				c.text = make(map[string]*strings.Builder)
			}
			if c.text[key] == nil {
				c.text[key] = new(strings.Builder)
			}
			c.text[key].WriteString(common.JsonRawMessageToString(value))
		case "annotations":
			var items []common.RawMessage
			if common.Unmarshal(value, &items) != nil {
				return errUnmergeableSSE
			}
			previous, _ := c.Message[key].([]common.RawMessage)
			c.Message[key] = append(previous, items...)
		case "tool_calls":
			if err := c.addToolCalls(value); err != nil {
				return err
			}
		case "function_call":
			var function chatFunctionDelta
			if common.Unmarshal(value, &function) != nil {
				return errUnmergeableSSE
			}
			if c.functionCall == nil {
				c.functionCall = new(archivedChatFunctionCall)
				c.Message[key] = c.functionCall
			}
			c.functionCall.add(function)
		default:
			c.Message[key] = value
		}
	}
	return nil
}

func (c *archivedChatChoice) addToolCalls(value common.RawMessage) error {
	var calls []struct {
		Index    *int               `json:"index"`
		ID       string             `json:"id"`
		Type     string             `json:"type"`
		Function *chatFunctionDelta `json:"function"`
	}
	if common.Unmarshal(value, &calls) != nil {
		return errUnmergeableSSE
	}
	if c.toolCalls == nil {
		c.toolCalls = make(map[int]*archivedChatToolCall)
	}
	for position, delta := range calls {
		index := position
		if delta.Index != nil {
			index = *delta.Index
		}
		if index < 0 || (delta.Type != "" && delta.Type != "function") {
			return errUnmergeableSSE
		}
		call := c.toolCalls[index]
		if call == nil {
			call = &archivedChatToolCall{Type: "function"}
			c.toolCalls[index] = call
		}
		if delta.ID != "" {
			call.ID = delta.ID
		}
		if delta.Function != nil {
			if call.Function == nil {
				call.Function = new(archivedChatFunctionCall)
			}
			call.Function.add(*delta.Function)
		}
	}
	return nil
}

func (a *chatArchive) response() ([]byte, error) {
	choices := make([]*archivedChatChoice, 0, len(a.choices))
	for _, index := range slices.Sorted(maps.Keys(a.choices)) {
		choice := a.choices[index]
		for field, text := range choice.text {
			choice.Message[field] = text.String()
		}
		if len(choice.toolCalls) != 0 {
			calls := make([]*archivedChatToolCall, 0, len(choice.toolCalls))
			for _, index := range slices.Sorted(maps.Keys(choice.toolCalls)) {
				calls = append(calls, choice.toolCalls[index])
			}
			choice.Message["tool_calls"] = calls
		}
		choices = append(choices, choice)
	}
	a.fields["object"] = "chat.completion"
	a.fields["choices"] = choices
	return common.Marshal(a.fields)
}
