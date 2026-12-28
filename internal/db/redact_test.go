package db

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"
)

func TestRedactErrorShortPasswordKeepsUnrelatedText(t *testing.T) {
	t.Parallel()

	sentinel := errors.New("连接失败")
	original := fmt.Errorf(
		`postgres://app:1@127.0.0.1:59999/x failed: password=1 password='1' (SQLSTATE 28P01): %w`,
		sentinel,
	)
	redacted := redactError(original, "1")
	if redacted == original {
		t.Fatal("包含密码的错误应返回脱敏后的错误")
	}
	message := redacted.Error()
	for _, want := range []string{
		"postgres://app:***@127.0.0.1:59999/x",
		"password=***",
		"password='***'",
		"SQLSTATE 28P01",
	} {
		if !strings.Contains(message, want) {
			t.Errorf("短密码脱敏后应保留 %q：%s", want, message)
		}
	}
	if strings.Contains(message, ":1@") || strings.Contains(message, "password=1") {
		t.Fatalf("短密码仍出现在凭据结构中：%s", message)
	}
	if !errors.Is(redacted, sentinel) {
		t.Fatalf("脱敏后应保留原始错误链：%v", redacted)
	}
}

func TestRedactErrorStructuredAndRawSecrets(t *testing.T) {
	t.Parallel()

	sentinel := errors.New("底层错误")
	secret := "Sup3r@Secret"
	encoded := url.PathEscape(secret)
	original := fmt.Errorf(
		"postgres://user:%s@db.local:5432/app host=db.local password=%s Passwd='%s' raw %s: %w",
		encoded, secret, secret, secret, sentinel,
	)
	redacted := redactError(original, secret)
	message := redacted.Error()
	for _, forbidden := range []string{secret, encoded} {
		if strings.Contains(message, forbidden) {
			t.Fatalf("脱敏后的错误仍包含密码 %q：%s", forbidden, message)
		}
	}
	for _, want := range []string{
		"postgres://user:***@db.local:5432/app",
		"password=***",
		"Passwd='***'",
		"raw ***",
	} {
		if !strings.Contains(message, want) {
			t.Errorf("脱敏后的错误应包含 %q：%s", want, message)
		}
	}
	if !errors.Is(redacted, sentinel) {
		t.Fatalf("脱敏后应保留原始错误链：%v", redacted)
	}
}

func TestRedactErrorStructuredFieldsEvenWhenSecretDiffers(t *testing.T) {
	t.Parallel()

	original := errors.New(`connect failed: host=db.local password=other Passwd='with space' user=app`)
	redacted := redactError(original, "unrelated-secret")
	message := redacted.Error()
	for _, forbidden := range []string{"other", "with space"} {
		if strings.Contains(message, forbidden) {
			t.Fatalf("password/Passwd 字段值应被脱敏，仍包含 %q：%s", forbidden, message)
		}
	}
	for _, want := range []string{"host=db.local", "password=***", "Passwd='***'", "user=app"} {
		if !strings.Contains(message, want) {
			t.Errorf("结构化脱敏不应破坏其他字段 %q：%s", want, message)
		}
	}
}

func TestRedactErrorSpecialCharactersAndEncodedForms(t *testing.T) {
	t.Parallel()

	password := "p@ss w/ord?#"
	queryEncoded := url.QueryEscape(password)
	pathEncoded := url.PathEscape(password)
	original := fmt.Errorf(
		"postgres://u:%s@host/db?password=%s raw=%s path=%s",
		queryEncoded, queryEncoded, password, pathEncoded,
	)
	redacted := redactError(original, password)
	message := redacted.Error()
	for _, forbidden := range []string{password, queryEncoded, pathEncoded} {
		if strings.Contains(message, forbidden) {
			t.Fatalf("特殊字符密码或其编码仍出现在错误中 %q：%s", forbidden, message)
		}
	}
	if !strings.Contains(message, "postgres://u:***@host/db") {
		t.Fatalf("URL userinfo 结构应保留：%s", message)
	}
	if !strings.Contains(message, "***") {
		t.Fatalf("脱敏结果应包含 ***：%s", message)
	}
}
