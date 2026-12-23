package core

import (
	"strings"
	"testing"
)

func TestValidateOutboundReq(t *testing.T) {
	validCases := []OutboundSendReq{
		{
			TargetID: "oc_example_group_001",
			Text:     "MR !74 已提交，请帮忙 review",
		},
		{
			TargetID: "ou_example_user_001",
			Format:   OutboundFormatMarkdown,
			Title:    "发布通知",
			Text:     "**v1.0.55** 已上线",
			Mentions: []OutboundMention{{OpenID: "ou_12345678", Name: "Alice"}},
		},
		{
			ReplyToMsgID:  "om_abcdef123456",
			ReplyInThread: true,
			Format:        OutboundFormatCard,
			Card:          map[string]any{"schema": "2.0", "header": map[string]any{"title": map[string]any{"content": "OK"}}},
		},
	}

	for i, tc := range validCases {
		norm := NormalizeOutboundReq(tc)
		if err := ValidateOutboundReq(norm); err != nil {
			t.Fatalf("case %d: expected valid, got %v", i, err)
		}
	}

	invalidCases := []struct {
		name string
		req  OutboundSendReq
		want string
	}{
		{
			name: "missing target and reply_to",
			req:  OutboundSendReq{Text: "hi"},
			want: "target_id or reply_to",
		},
		{
			name: "bad chat_id prefix",
			req:  OutboundSendReq{TargetType: "chat_id", TargetID: "bad_123", Text: "hi"},
			want: "invalid chat_id",
		},
		{
			name: "bad open_id prefix",
			req:  OutboundSendReq{TargetType: "open_id", TargetID: "oc_123456", Text: "hi"},
			want: "invalid open_id",
		},
		{
			name: "at all in text",
			req:  OutboundSendReq{TargetID: "oc_123456", Text: "hello @all please check"},
			want: "@all",
		},
		{
			name: "at suoyouren in text",
			req:  OutboundSendReq{TargetID: "oc_123456", Text: "请 @所有人 注意"},
			want: "@all",
		},
		{
			name: "at all html tag",
			req:  OutboundSendReq{TargetID: "oc_123456", Text: `<at user_id="all">所有人</at> hi`},
			want: "@all",
		},
		{
			name: "at all mention struct",
			req:  OutboundSendReq{TargetID: "oc_123456", Text: "hi", Mentions: []OutboundMention{{OpenID: "all"}}},
			want: "@all",
		},
		{
			name: "at all inside card",
			req: OutboundSendReq{
				TargetID: "oc_123456",
				Format:   OutboundFormatCard,
				Card:     map[string]any{"body": map[string]any{"text": `<at id="all" user_id="all"></at>`}},
			},
			want: "@all",
		},
		{
			name: "email is not at-all",
			req:  OutboundSendReq{TargetID: "oc_123456", Text: "empty", Format: OutboundFormatCard},
			want: "card payload is required",
		},
		{
			name: "reply_in_thread without reply_to",
			req:  OutboundSendReq{TargetID: "oc_123456", ReplyInThread: true, Text: "hi"},
			want: "reply_in_thread requires reply_to",
		},
	}

	for _, tc := range invalidCases {
		norm := NormalizeOutboundReq(tc.req)
		err := ValidateOutboundReq(norm)
		if err == nil {
			t.Fatalf("%s: expected error containing %q, got nil", tc.name, tc.want)
		}
		if !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: expected error containing %q, got %q", tc.name, tc.want, err.Error())
		}
	}

	// Ensure legitimate email containing "all" is NOT falsely flagged as @all.
	emailReq := NormalizeOutboundReq(OutboundSendReq{
		TargetID: "oc_123456",
		Text:     "contact dev@allhands.example.com for details",
	})
	if err := ValidateOutboundReq(emailReq); err != nil {
		t.Fatalf("expected email address to pass validation, got %v", err)
	}
}

func TestComputeOutboundPayloadSHA256Deterministic(t *testing.T) {
	reqA := OutboundSendReq{
		TargetID: "oc_123456",
		Format:   OutboundFormatMarkdown,
		Text:     "hello",
		Mentions: []OutboundMention{
			{OpenID: "ou_bbbb1111", Name: "B"},
			{OpenID: "ou_aaaa1111", Name: "A"},
		},
		Card: nil,
	}
	reqB := OutboundSendReq{
		Identity:   OutboundIdentityBot,
		TargetType: "chat_id",
		TargetID:   "oc_123456",
		Format:     OutboundFormatMarkdown,
		Text:       "hello",
		Mentions: []OutboundMention{
			{OpenID: "ou_aaaa1111", Name: "A"},
			{OpenID: "ou_bbbb1111", Name: "B"},
		},
		Reason:         "ignored in payload digest",
		IdempotencyKey: "also-ignored",
	}

	sumA, err := ComputeOutboundPayloadSHA256(reqA)
	if err != nil {
		t.Fatalf("sumA failed: %v", err)
	}
	sumB, err := ComputeOutboundPayloadSHA256(reqB)
	if err != nil {
		t.Fatalf("sumB failed: %v", err)
	}
	if sumA != sumB {
		t.Fatalf("expected identical payload digest, got %s vs %s", sumA, sumB)
	}

	reqTampered := reqB
	reqTampered.Text = "hello!"
	sumT, err := ComputeOutboundPayloadSHA256(reqTampered)
	if err != nil {
		t.Fatalf("sumT failed: %v", err)
	}
	if sumT == sumA {
		t.Fatal("expected tampered payload to produce different digest")
	}
}
