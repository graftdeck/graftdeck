package webdriver

import (
	"encoding/json"
	"errors"
)

var nfcAppium = map[string]appiumCommand{
	"nfcPresentTag": func(tag map[string]any) (appiumAction, error) {
		return nfcAction("nfc_tag", map[string]any{"action": "present", "tag": tag}), nil
	},
	"nfcRemoveTag": nfcTagAction("remove"),
	"nfcStatus":    nfcTagAction("status"),
	"nfcSendApdu": func(args map[string]any) (appiumAction, error) {
		if args["apdus"] == nil {
			return appiumAction{}, errors.New("apdus is required")
		}
		return nfcAction("nfc_apdu", selectArgs(args, "apdus")), nil
	},
}

func nfcTagAction(action string) appiumCommand {
	return func(args map[string]any) (appiumAction, error) {
		if len(args) != 0 {
			return appiumAction{}, errors.New("this NFC command takes no arguments")
		}
		return nfcAction("nfc_tag", map[string]any{"action": action}), nil
	}
}

func nfcAction(tool string, args map[string]any) appiumAction {
	return appiumAction{tool: tool, args: args, nfc: true, result: func(raw json.RawMessage) (any, error) {
		var envelope struct {
			Structured json.RawMessage `json:"structuredContent"`
		}
		if json.Unmarshal(raw, &envelope) != nil || len(envelope.Structured) == 0 || envelope.Structured[0] != '{' {
			return nil, errors.New("expected structured NFC result")
		}
		return envelope.Structured, nil
	}}
}
