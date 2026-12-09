package pii

import (
	"strings"
	"testing"
)

func TestParseDuplicateKey(t *testing.T) {
	tests := []struct {
		name      string
		text      string
		wantOK    bool
		wantIndex string
		wantMsg   string
	}{
		{
			name:      "insert write exception",
			text:      `write exception: write errors: [E11000 duplicate key error collection: rmi.chat_memory index: phone_number_1_memory_name_1 dup key: { phone_number: "5521999990000", memory_name: "preferencias" }]`,
			wantOK:    true,
			wantIndex: "phone_number_1_memory_name_1",
			wantMsg:   "write exception: write errors: [duplicate key error (code 11000, index phone_number_1_memory_name_1)]",
		},
		{
			name:      "verification index with the CPF",
			text:      `write exception: write errors: [E11000 duplicate key error collection: rmi.phone_verifications index: cpf_1_phone_number_1 dup key: { cpf: "12345678901", phone_number: "5521999990000" }]`,
			wantOK:    true,
			wantIndex: "cpf_1_phone_number_1",
			wantMsg:   "write exception: write errors: [duplicate key error (code 11000, index cpf_1_phone_number_1)]",
		},
		{
			name:      "bulk write exception",
			text:      `bulk write exception: write errors: [E11000 duplicate key error collection: rmi.chat_memory index: phone_number_1_memory_name_1 dup key: { phone_number: "5521999990000", memory_name: "x" }]`,
			wantOK:    true,
			wantIndex: "phone_number_1_memory_name_1",
			wantMsg:   "bulk write exception: write errors: [duplicate key error (code 11000, index phone_number_1_memory_name_1)]",
		},
		{
			name:      "newer servers wrap the update error and the bracket stays balanced",
			text:      `write exception: write errors: [Plan executor error during update :: caused by :: E11000 duplicate key error collection: rmi.phone_verifications index: cpf_1_phone_number_1 dup key: { cpf: "12345678901", phone_number: "5521999990000" }]`,
			wantOK:    true,
			wantIndex: "cpf_1_phone_number_1",
			wantMsg:   "write exception: write errors: [Plan executor error during update :: caused by :: duplicate key error (code 11000, index cpf_1_phone_number_1)]",
		},
		{
			name:      "command error keeps its context",
			text:      `(DuplicateKey) Plan executor error during findAndModify :: caused by :: E11000 duplicate key error collection: rmi.t index: cpf_1 dup key: { cpf: "12345678901" }`,
			wantOK:    true,
			wantIndex: "cpf_1",
			wantMsg:   "(DuplicateKey) Plan executor error during findAndModify :: caused by :: duplicate key error (code 11000, index cpf_1)",
		},
		{
			name:      "wrapped by the caller",
			text:      `failed to create verification record: write exception: write errors: [E11000 duplicate key error collection: rmi.v index: cpf_1_phone_number_1 dup key: { cpf: "12345678901", phone_number: "5521999990000" }]`,
			wantOK:    true,
			wantIndex: "cpf_1_phone_number_1",
			wantMsg:   "failed to create verification record: write exception: write errors: [duplicate key error (code 11000, index cpf_1_phone_number_1)]",
		},
		{
			name:      "values with quotes, braces and the marker itself are never read",
			text:      `write exception: write errors: [E11000 duplicate key error collection: rmi.chat_memory index: phone_number_1_memory_name_1 dup key: { phone_number: "5521999990000", memory_name: "a"}b } dup key: { x" }]`,
			wantOK:    true,
			wantIndex: "phone_number_1_memory_name_1",
			wantMsg:   "write exception: write errors: [duplicate key error (code 11000, index phone_number_1_memory_name_1)]",
		},
		{
			name:      "second error of a bulk write is dropped with the rest",
			text:      `bulk write exception: write errors: [E11000 duplicate key error collection: d.c index: cpf_1 dup key: { cpf: "11111111111" }, E11000 duplicate key error collection: d.c index: cpf_1 dup key: { cpf: "22222222222" }]`,
			wantOK:    true,
			wantIndex: "cpf_1",
			wantMsg:   "bulk write exception: write errors: [duplicate key error (code 11000, index cpf_1)]",
		},
		{
			name:      "no E11000 head: the format is unknown, so nothing before the marker is kept",
			text:      `odd wrapper: duplicate key error collection: d.c index: cpf_1 dup key: { cpf: "11111111111" }`,
			wantOK:    true,
			wantIndex: "cpf_1",
			wantMsg:   "duplicate key error (code 11000, index cpf_1)",
		},
		{
			name:      "unreadable index name is dropped",
			text:      `write exception: write errors: [E11000 duplicate key error collection: d.c index: bad name{ dup key: { cpf: "11111111111" }]`,
			wantOK:    true,
			wantIndex: "",
			wantMsg:   "write exception: write errors: [duplicate key error (code 11000)]",
		},
		{
			name:      "marker without anything else",
			text:      `dup key: { cpf: "11111111111" }`,
			wantOK:    true,
			wantIndex: "",
			wantMsg:   "duplicate key error (code 11000)",
		},
		{
			name:   "other error is not a duplicate key",
			text:   "write exception: write errors: [Document failed validation]",
			wantOK: false,
		},
		{
			name:   "empty text",
			text:   "",
			wantOK: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := ParseDuplicateKey(tt.text)
			if ok != tt.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tt.wantOK)
			}
			if !ok {
				return
			}
			if got.Code != DuplicateKeyCode {
				t.Errorf("Code = %d, want %d", got.Code, DuplicateKeyCode)
			}
			if got.Index != tt.wantIndex {
				t.Errorf("Index = %q, want %q", got.Index, tt.wantIndex)
			}
			if got.Message != tt.wantMsg {
				t.Errorf("Message = %q, want %q", got.Message, tt.wantMsg)
			}
			for _, leaked := range []string{"5521999990000", "12345678901", "11111111111", "22222222222", "preferencias", "dup key", "rmi.", "d.c"} {
				if strings.Contains(got.Message, leaked) {
					t.Errorf("Message %q still holds %q", got.Message, leaked)
				}
			}
		})
	}
}

func TestRedactDuplicateKey(t *testing.T) {
	const raw = `write exception: write errors: [E11000 duplicate key error collection: rmi.chat_memory index: phone_number_1_memory_name_1 dup key: { phone_number: "5521999990000", memory_name: "x" }]`
	const want = "write exception: write errors: [duplicate key error (code 11000, index phone_number_1_memory_name_1)]"

	got := RedactDuplicateKey(raw)
	if got != want {
		t.Fatalf("RedactDuplicateKey = %q, want %q", got, want)
	}
	if again := RedactDuplicateKey(got); again != got {
		t.Errorf("not idempotent: %q then %q", got, again)
	}
	if other := "connection refused"; RedactDuplicateKey(other) != other {
		t.Errorf("text without a duplicate key changed: %q", RedactDuplicateKey(other))
	}
}

func TestDuplicateKeyDescription(t *testing.T) {
	if got, want := DuplicateKeyDescription(""), "duplicate key error (code 11000)"; got != want {
		t.Errorf("without index = %q, want %q", got, want)
	}
	if got, want := DuplicateKeyDescription("cpf_1"), "duplicate key error (code 11000, index cpf_1)"; got != want {
		t.Errorf("with index = %q, want %q", got, want)
	}
}
