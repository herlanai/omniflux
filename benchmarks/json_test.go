package benchmarks

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"testing"

	"github.com/herlanai/omnison"
)

type message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type chat struct {
	Model    string    `json:"model"`
	Messages []message `json:"messages"`
	Stream   bool      `json:"stream"`
}

func strictStandard(data []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return err
	}
	if err := d.Decode(new(json.RawMessage)); err != io.EOF {
		return fmt.Errorf("trailing data: %v", err)
	}
	return nil
}

func conversationFixture() chat {
	conversation := chat{Model: "example-model", Stream: true}
	for range 32 {
		conversation.Messages = append(conversation.Messages, message{"user", "Describe the Go HTTP request lifecycle, including headers, deadlines and request cancellation."})
	}
	return conversation
}

// BenchmarkJSON compares the same shapes with HTML escaping and strict input checks.
func BenchmarkJSON(b *testing.B) {
	conversation := conversationFixture()
	for _, codec := range []struct {
		name   string
		encode func(any) ([]byte, error)
		decode func([]byte, any) error
	}{
		{"Std", json.Marshal, strictStandard},
		{"Omnison", omnison.Marshal, omnison.UnmarshalStrict},
	} {
		for _, tc := range []struct {
			name string
			v    any
			dst  func() any
		}{
			{"Small", payload{"42"}, func() any { return new(payload) }},
			{"Chat", conversation, func() any { return new(chat) }},
		} {
			wire, _ := json.Marshal(tc.v)
			b.Run(tc.name+"/Encode/"+codec.name, func(b *testing.B) {
				if raw, err := codec.encode(tc.v); err != nil || !bytes.Equal(raw, wire) {
					b.Fatal(err, string(raw))
				}
				b.ReportAllocs()
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					if _, err := codec.encode(tc.v); err != nil {
						b.Fatal(err)
					}
				}
			})
			b.Run(tc.name+"/Decode/"+codec.name, func(b *testing.B) {
				dst := tc.dst()
				if err := codec.decode(wire, dst); err != nil {
					b.Fatal(err)
				}
				if raw, _ := json.Marshal(dst); !bytes.Equal(raw, wire) {
					b.Fatal("decode mismatch")
				}
				b.ReportAllocs()
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					if err := codec.decode(wire, tc.dst()); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}
