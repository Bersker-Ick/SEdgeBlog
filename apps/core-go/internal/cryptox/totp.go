package cryptox

import (
	"crypto/hmac"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"time"
)

var ErrTOTPConfiguration = errors.New("invalid TOTP secret or time configuration")

// TOTPResult matches otplib's successful result. On failure Valid is false;
// other fields have no meaning. The caller MUST atomically update the persisted
// last_accepted_step only if it is smaller than TimeStep in the login transaction.
type TOTPResult struct {
	Valid    bool  `json:"valid"`
	Delta    int64 `json:"delta,omitempty"`
	Epoch    int64 `json:"epoch,omitempty"`
	TimeStep int64 `json:"timeStep,omitempty"`
}

// VerifyTOTP uses the application's SHA-1, six digits, 30-second period and
// symmetric 30-second tolerance. lastAcceptedStep=-1 represents no previous use.
// Matches are searched oldest first, just like otplib 13's verifySync.
func VerifyTOTP(secret, token string, at time.Time, lastAcceptedStep int64) (TOTPResult, error) {
	if len(token) != 6 {
		return TOTPResult{}, nil
	}
	for _, c := range token {
		if c < '0' || c > '9' {
			return TOTPResult{}, nil
		}
	}
	epoch := at.Unix()
	if epoch < 0 || lastAcceptedStep < -1 || epoch > (1<<53)-1-30 {
		return TOTPResult{}, ErrTOTPConfiguration
	}
	// The application generates unpadded Base32; padded input is accepted only
	// when its padding is canonical, as in otplib's Base32 plugin.
	secret = strings.ToUpper(secret)
	for _, char := range secret {
		if !((char >= 'A' && char <= 'Z') || (char >= '2' && char <= '7') || char == '=') {
			return TOTPResult{}, ErrTOTPConfiguration
		}
	}
	var key []byte
	var err error
	if strings.Contains(secret, "=") {
		key, err = base32.StdEncoding.DecodeString(secret)
	} else {
		key, err = base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(secret)
	}
	if err != nil || len(key) < 16 {
		return TOTPResult{}, ErrTOTPConfiguration
	}
	minimum := (epoch - 30) / 30
	if minimum < 0 {
		minimum = 0
	}
	maximum, current := (epoch+30)/30, epoch/30
	if lastAcceptedStep > maximum {
		return TOTPResult{}, ErrTOTPConfiguration
	}
	for step := minimum; step <= maximum; step++ {
		if step <= lastAcceptedStep {
			continue
		}
		var counter [8]byte
		binary.BigEndian.PutUint64(counter[:], uint64(step))
		mac := hmac.New(sha1.New, key)
		_, _ = mac.Write(counter[:])
		digest := mac.Sum(nil)
		offset := digest[len(digest)-1] & 15
		value := binary.BigEndian.Uint32(digest[offset:offset+4]) & 0x7fffffff
		candidate := fmt.Sprintf("%06d", value%1_000_000)
		if subtle.ConstantTimeCompare([]byte(candidate), []byte(token)) == 1 {
			return TOTPResult{Valid: true, Delta: step - current, Epoch: step * 30, TimeStep: step}, nil
		}
	}
	return TOTPResult{}, nil
}
