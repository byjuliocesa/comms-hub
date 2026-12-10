package channel

import (
	"testing"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	waEvents "go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

func phoneJID(n string) types.JID { return types.NewJID(n, types.DefaultUserServer) }

func textEvent(src types.MessageSource, msg *waE2E.Message) *waEvents.Message {
	return &waEvents.Message{Info: types.MessageInfo{MessageSource: src, ID: "m1"}, Message: msg}
}

func TestIncoming(t *testing.T) {
	owner := phoneJID("557188880000")
	lid := types.NewJID("123456789", types.HiddenUserServer)
	plain := &waE2E.Message{Conversation: proto.String("  oi  ")}

	tests := []struct {
		name     string
		ev       *waEvents.Message
		wantOK   bool
		wantFrom string
		wantText string
		wantRe   string
	}{
		{"número direto", textEvent(types.MessageSource{Chat: owner, Sender: owner}, plain), true, "557188880000", "oi", ""},
		{"remetente LID usa SenderAlt", textEvent(types.MessageSource{Chat: lid, Sender: lid, SenderAlt: owner}, plain), true, "557188880000", "oi", ""},
		{"grupo é ignorado", textEvent(types.MessageSource{Chat: owner, Sender: owner, IsGroup: true}, plain), false, "", "", ""},
		{"própria mensagem é ignorada", textEvent(types.MessageSource{Chat: owner, Sender: owner, IsFromMe: true}, plain), false, "", "", ""},
		{"reação é ignorada", textEvent(types.MessageSource{Chat: owner, Sender: owner}, &waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{Text: proto.String("👍")}}), false, "", "", ""},
		{"só espaços é ignorado", textEvent(types.MessageSource{Chat: owner, Sender: owner}, &waE2E.Message{Conversation: proto.String("   ")}), false, "", "", ""},
		{"reply guarda o id citado", textEvent(types.MessageSource{Chat: owner, Sender: owner}, &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text:        proto.String("sim"),
			ContextInfo: &waE2E.ContextInfo{StanzaID: proto.String("orig")},
		}}), true, "557188880000", "sim", "orig"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m, ok := incoming(tt.ev, false)
			if ok != tt.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tt.wantOK)
			}
			if !ok {
				return
			}
			if m.From != tt.wantFrom || m.Text != tt.wantText || m.ReplyTo != tt.wantRe {
				t.Fatalf("got From=%q Text=%q ReplyTo=%q", m.From, m.Text, m.ReplyTo)
			}
			if m.Chat != tt.ev.Info.Chat.String() {
				t.Fatalf("Chat = %q, want %q", m.Chat, tt.ev.Info.Chat.String())
			}
		})
	}
}

func TestSamePhone(t *testing.T) {
	tests := []struct {
		a, b string
		want bool
	}{
		{"5571988880000", "557188880000", true}, // com e sem o 9
		{"+55 (71) 98888-0000", "71988880000", true},
		{"5571988880000", "5571988880001", false},
		{"", "", false},
	}
	for _, tt := range tests {
		if got := SamePhone(tt.a, tt.b); got != tt.want {
			t.Errorf("SamePhone(%q, %q) = %v, want %v", tt.a, tt.b, got, tt.want)
		}
	}
}

func TestIncomingArchiveKeepsOwnAndGroups(t *testing.T) {
	me := phoneJID("557188880000")
	group := types.NewJID("1203630", types.GroupServer)
	plain := &waE2E.Message{Conversation: proto.String("oi")}
	if m, ok := incoming(textEvent(types.MessageSource{Chat: me, Sender: me, IsFromMe: true}, plain), true); !ok || !m.FromMe {
		t.Fatalf("própria: ok=%v %+v", ok, m)
	}
	if m, ok := incoming(textEvent(types.MessageSource{Chat: group, Sender: me, IsGroup: true}, plain), true); !ok || !m.Group {
		t.Fatalf("grupo: ok=%v %+v", ok, m)
	}
	status := types.NewJID("status", types.BroadcastServer)
	if _, ok := incoming(textEvent(types.MessageSource{Chat: status, Sender: me}, plain), true); ok {
		t.Fatal("status entrou")
	}
}
