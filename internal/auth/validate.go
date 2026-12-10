package auth

import (
	"strings"
	"unicode/utf8"
)

// InvalidError says which rule a username or password broke. Its value is a
// code the web pages turn into a message.
type InvalidError string

const (
	ErrUsernameInvalid  InvalidError = "username_invalid"
	ErrPasswordTooShort InvalidError = "password_too_short"
	ErrPasswordTooLong  InvalidError = "password_too_long"
	ErrPasswordMismatch InvalidError = "password_mismatch"
)

func (e InvalidError) Error() string { return string(e) }

const (
	maxUsernameLen = 64
	minPasswordLen = 12  // characters, not bytes
	maxPasswordLen = 256 // characters, not bytes
)

// validateUsername accepts 1 to 64 ASCII letters, digits, '.', '_' and '-'.
func validateUsername(name string) error {
	if name == "" || len(name) > maxUsernameLen {
		return ErrUsernameInvalid
	}
	for _, r := range name {
		ok := 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9' || strings.ContainsRune("._-", r)
		if !ok {
			return ErrUsernameInvalid
		}
	}
	return nil
}

// validatePassword accepts 12 to 256 characters of any kind, typed the same twice.
func validatePassword(password, confirm string) error {
	switch n := utf8.RuneCountInString(password); {
	case n < minPasswordLen:
		return ErrPasswordTooShort
	case n > maxPasswordLen:
		return ErrPasswordTooLong
	case password != confirm:
		return ErrPasswordMismatch
	}
	return nil
}

// usernameKey is the form of a username used to find its account, whatever its case.
func usernameKey(name string) string { return strings.ToLower(name) }
