package fixtures

import (
	"encoding/base64"
	"regexp"
	"strings"
	"testing"
)

// Структурный тест: формат и длины ключей. Криптографическая корректность деривации доказывается
// рантайм-оракулом — SCRAM-хендшейком реального прокси против сгенерированного верификатора
// (live-smoke 0.6, контракт-тест 0.7): неверная деривация не аутентифицируется.
func TestNewSCRAMVerifierFormat(t *testing.T) {
	v, err := NewSCRAMVerifier("secret-password", []byte("0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`^SCRAM-SHA-256\$4096:([A-Za-z0-9+/=]+)\$([A-Za-z0-9+/=]+):([A-Za-z0-9+/=]+)$`)
	m := re.FindStringSubmatch(v)
	if m == nil {
		t.Fatalf("формат не совпал (эталон secret.rs:32-50): %q", v)
	}
	for i, want := range []int{16, 32, 32} {
		raw, err := base64.StdEncoding.DecodeString(m[i+1])
		if err != nil || len(raw) != want {
			t.Errorf("часть %d: len=%d want=%d err=%v", i+1, len(raw), want, err)
		}
	}
	// детерминизм при фиксированной соли
	v2, _ := NewSCRAMVerifier("secret-password", []byte("0123456789abcdef"))
	if v != v2 {
		t.Error("деривация недетерминирована при фиксированной соли")
	}
	// другая соль — другой верификатор
	v3, _ := NewSCRAMVerifier("secret-password", []byte("fedcba9876543210"))
	if v == v3 {
		t.Error("соль не влияет на верификатор")
	}
	// случайная соль
	v4, err := NewSCRAMVerifier("secret-password", nil)
	if err != nil || !strings.HasPrefix(v4, "SCRAM-SHA-256$4096:") {
		t.Errorf("random salt: %q err=%v", v4, err)
	}
}

// Golden-вектор: кросс-проверка деривации против НЕЗАВИСИМОЙ реализации (Python hashlib/hmac),
// а не против собственного кода. Ловит регрессию деривации (перепутанный HMAC-label "Client key"
// vs "Client Key", своп StoredKey/ServerKey) в `make test` — без docker-gated smoke. Параметры
// (password "pencil", salt из RFC 7677 §3); ожидаемое — вычислено python3 hashlib.pbkdf2_hmac.
func TestNewSCRAMVerifierGoldenVector(t *testing.T) {
	salt, _ := base64.StdEncoding.DecodeString("W22ZaJ0SNY7soEsUEjb6gQ==")
	got, err := NewSCRAMVerifier("pencil", salt)
	if err != nil {
		t.Fatal(err)
	}
	const want = "SCRAM-SHA-256$4096:W22ZaJ0SNY7soEsUEjb6gQ==$WG5d8oPm3OtcPnkdi4Uo7BkeZkBFzpcXkuLmtbsT4qY=:wfPLwcE6nTWhTAmQ7tl2KeoiWGPlZqQxSrmfPwDl2dU="
	if got != want {
		t.Errorf("golden-вектор не совпал (регрессия деривации?):\n got=%s\nwant=%s", got, want)
	}
}
