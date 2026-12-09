package channel

import (
	"context"
	"testing"
)

func TestEchoRecordsSentMessages(t *testing.T) {
	e := NewEcho()
	id, err := e.Send(context.Background(), "destino", Message{Text: "oi"})
	if err != nil {
		t.Fatal(err)
	}
	if id != "echo-1" {
		t.Fatalf("id = %q, want echo-1", id)
	}
	got := e.Sent()
	if len(got) != 1 || got[0].Text != "oi" || got[0].Channel != "echo" {
		t.Fatalf("sent = %+v", got)
	}
}
