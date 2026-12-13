package tlsfingerprint

import (
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	utls "github.com/refraction-networking/utls"
)

// UniqueAccountFingerprintCapacity is the number of deterministic account
// slots supported by the built-in unique variant generator. It is deliberately
// finite so an account can never silently fall back to a duplicate profile.
const UniqueAccountFingerprintCapacity uint64 = 64 * 362880

// ProfileFingerprint contains the canonical values used by JA3 and JA4.
// Raw values are retained because the hashes alone hide collisions during
// diagnostics and tests.
type ProfileFingerprint struct {
	JA3Raw string
	JA3    string
	JA4Raw string
	JA4    string
}

// Fingerprint calculates the client-side JA3 and JA4 values represented by a
// profile. It follows the canonical algorithms and excludes GREASE values.
func Fingerprint(profile *Profile) (ProfileFingerprint, error) {
	if profile == nil {
		return ProfileFingerprint{}, fmt.Errorf("TLS profile is nil")
	}
	if profile.ValidationError != "" {
		return ProfileFingerprint{}, fmt.Errorf("TLS profile is invalid: %s", profile.ValidationError)
	}

	ciphers := effectiveCipherSuites(profile)
	extensions := effectiveExtensions(profile)
	curves := effectiveCurves(profile)
	points := effectivePointFormats(profile)
	signatures := effectiveSignatureAlgorithms(profile)
	versions := effectiveSupportedVersions(profile)
	alpn := effectiveALPN(profile)

	ja3Version := 771 // uTLS sends the TLS 1.2 legacy ClientHello version for TLS 1.3.
	ja3Raw := strings.Join([]string{
		strconv.Itoa(ja3Version),
		joinUint16(ciphers, false),
		joinUint16(extensions, true),
		joinUint16(curves, true),
		joinUint16(points, false),
	}, ",")
	ja3Sum := md5.Sum([]byte(ja3Raw))

	version := highestTLSVersion(versions)
	versionLabel := "00"
	switch version {
	case 0x0304:
		versionLabel = "13"
	case 0x0303:
		versionLabel = "12"
	case 0x0302:
		versionLabel = "11"
	case 0x0301:
		versionLabel = "10"
	case 0x0300:
		versionLabel = "s3"
	}
	sni := "i"
	if containsUint16(extensions, 0) {
		sni = "d"
	}
	alpnLabel := ja4ALPNLabel(alpn)
	filteredCiphers := withoutGREASE(ciphers)
	filteredExtensions := withoutGREASE(extensions)
	ja4BInput := joinSortedHex(filteredCiphers)
	ja4B := truncatedSHA256(ja4BInput)
	ja4CInput := joinSortedHexWithout(filteredExtensions, 0, 16)
	if len(signatures) > 0 {
		ja4CInput += "_" + joinHex(signatures)
	}
	ja4C := truncatedSHA256(ja4CInput)
	ja4Prefix := fmt.Sprintf("t%s%s%02d%02d%s", versionLabel, sni,
		min99(len(filteredCiphers)), min99(len(filteredExtensions)), alpnLabel)
	return ProfileFingerprint{
		JA3Raw: ja3Raw,
		JA3:    hex.EncodeToString(ja3Sum[:]),
		JA4Raw: ja4Prefix + "_" + ja4BInput + "_" + ja4CInput,
		JA4:    ja4Prefix + "_" + ja4B + "_" + ja4C,
	}, nil
}

func min99(value int) int {
	if value > 99 {
		return 99
	}
	return value
}

func truncatedSHA256(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])[:12]
}

func joinUint16(values []uint16, omitGREASE bool) string {
	parts := make([]string, 0, len(values))
	for _, value := range values {
		if omitGREASE && isGREASEValue(value) {
			continue
		}
		parts = append(parts, strconv.Itoa(int(value)))
	}
	return strings.Join(parts, "-")
}

func joinHex(values []uint16) string {
	parts := make([]string, 0, len(values))
	for _, value := range values {
		parts = append(parts, fmt.Sprintf("%04x", value))
	}
	return strings.Join(parts, ",")
}

func joinSortedHex(values []uint16) string {
	filtered := withoutGREASE(values)
	sort.Slice(filtered, func(i, j int) bool { return filtered[i] < filtered[j] })
	return joinHex(filtered)
}

func joinSortedHexWithout(values []uint16, omitted ...uint16) string {
	set := make(map[uint16]struct{}, len(omitted))
	for _, value := range omitted {
		set[value] = struct{}{}
	}
	filtered := withoutGREASE(values)
	filtered = slicesWithout(filtered, set)
	sort.Slice(filtered, func(i, j int) bool { return filtered[i] < filtered[j] })
	return joinHex(filtered)
}

func slicesWithout(values []uint16, omitted map[uint16]struct{}) []uint16 {
	result := make([]uint16, 0, len(values))
	for _, value := range values {
		if _, ok := omitted[value]; !ok {
			result = append(result, value)
		}
	}
	return result
}

func withoutGREASE(values []uint16) []uint16 {
	result := make([]uint16, 0, len(values))
	for _, value := range values {
		if !isGREASEValue(value) {
			result = append(result, value)
		}
	}
	return result
}

func containsUint16(values []uint16, target uint16) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func highestTLSVersion(values []uint16) uint16 {
	var highest uint16
	for _, value := range values {
		if !isGREASEValue(value) && value > highest {
			highest = value
		}
	}
	return highest
}

func ja4ALPNLabel(values []string) string {
	if len(values) == 0 || values[0] == "" {
		return "00"
	}
	value := values[0]
	first := value[0]
	last := value[len(value)-1]
	if !isASCIIAlphaNumeric(first) || !isASCIIAlphaNumeric(last) {
		return fmt.Sprintf("%x%x", first, last)
	}
	return string([]byte{first, last})
}

func isASCIIAlphaNumeric(value byte) bool {
	return value >= '0' && value <= '9' || value >= 'A' && value <= 'Z' || value >= 'a' && value <= 'z'
}

func effectiveCipherSuites(profile *Profile) []uint16 {
	if len(profile.CipherSuites) > 0 {
		return append([]uint16(nil), profile.CipherSuites...)
	}
	return append([]uint16(nil), defaultCipherSuites...)
}

func effectiveExtensions(profile *Profile) []uint16 {
	if len(profile.Extensions) > 0 {
		return append([]uint16(nil), profile.Extensions...)
	}
	return append([]uint16(nil), defaultExtensionOrder...)
}

func effectiveCurves(profile *Profile) []uint16 {
	if len(profile.Curves) > 0 {
		return append([]uint16(nil), profile.Curves...)
	}
	result := make([]uint16, len(defaultCurves))
	for i, curve := range defaultCurves {
		result[i] = uint16(curve)
	}
	return result
}

func effectivePointFormats(profile *Profile) []uint16 {
	if len(profile.PointFormats) > 0 {
		return append([]uint16(nil), profile.PointFormats...)
	}
	return append([]uint16(nil), defaultPointFormats...)
}

func effectiveSignatureAlgorithms(profile *Profile) []uint16 {
	if len(profile.SignatureAlgorithms) > 0 {
		return append([]uint16(nil), profile.SignatureAlgorithms...)
	}
	result := make([]uint16, len(defaultSignatureAlgorithms))
	for i, signature := range defaultSignatureAlgorithms {
		result[i] = uint16(signature)
	}
	return result
}

func effectiveSupportedVersions(profile *Profile) []uint16 {
	if len(profile.SupportedVersions) > 0 {
		return append([]uint16(nil), profile.SupportedVersions...)
	}
	return []uint16{0x0304, 0x0303}
}

func effectiveALPN(profile *Profile) []string {
	if len(profile.ALPNProtocols) > 0 {
		return append([]string(nil), profile.ALPNProtocols...)
	}
	return []string{"http/1.1"}
}

// ForAccountUniqueVariant returns a deterministic profile whose canonical JA3
// and JA4 inputs differ for every supported account slot. The account ID is
// intentionally used as the slot so the result survives restarts and cache
// reordering without a random assignment table.
func ForAccountUniqueVariant(base *Profile, accountID int64) *Profile {
	result := cloneProfile(base)
	if accountID < 0 || uint64(accountID) >= UniqueAccountFingerprintCapacity {
		result.ValidationError = fmt.Sprintf("account id %d exceeds unique TLS fingerprint capacity %d", accountID, UniqueAccountFingerprintCapacity)
		return result
	}
	slot := uint64(accountID)
	result.UniquePerAccount = true
	result.AccountID = accountID
	// Freeze every default in the persisted profile so future releases do not
	// rotate existing account identities when their built-in defaults change.
	result.Curves = effectiveCurves(result)
	result.PointFormats = effectivePointFormats(result)
	result.SupportedVersions = effectiveSupportedVersions(result)
	// Native TLS transports (including WebSocket) use HTTP/1.1. Persist that
	// same ALPN for auxiliary browser operations instead of advertising h2 only
	// on some paths of the same account.
	result.ALPNProtocols = []string{"http/1.1"}
	if len(result.KeyShareGroups) == 0 {
		result.KeyShareGroups = []uint16{uint16(utls.X25519)}
	}
	if len(result.PSKModes) == 0 {
		result.PSKModes = []uint16{uint16(utls.PskModeDHE)}
	}
	result.EnableGREASE = false
	result.CipherSuites = unrankPermutation(defaultCipherSuites, slot)
	result.SignatureAlgorithms = unrankPermutationUint16(defaultSignatureAlgorithms, slot/64)
	result.Extensions = uniqueExtensionSet(slot % 64)
	result.ValidationError = ""
	return result
}

func cloneProfile(profile *Profile) *Profile {
	if profile == nil {
		return &Profile{}
	}
	result := *profile
	result.CipherSuites = append([]uint16(nil), profile.CipherSuites...)
	result.Curves = append([]uint16(nil), profile.Curves...)
	result.PointFormats = append([]uint16(nil), profile.PointFormats...)
	result.SignatureAlgorithms = append([]uint16(nil), profile.SignatureAlgorithms...)
	result.ALPNProtocols = append([]string(nil), profile.ALPNProtocols...)
	result.SupportedVersions = append([]uint16(nil), profile.SupportedVersions...)
	result.KeyShareGroups = append([]uint16(nil), profile.KeyShareGroups...)
	result.PSKModes = append([]uint16(nil), profile.PSKModes...)
	result.Extensions = append([]uint16(nil), profile.Extensions...)
	return &result
}

func unrankPermutation(values []uint16, rank uint64) []uint16 {
	copyValues := append([]uint16(nil), values...)
	result := make([]uint16, 0, len(copyValues))
	for remaining := len(copyValues); remaining > 0; remaining-- {
		factorial := factorialUint64(remaining - 1)
		index := uint64(0)
		if factorial > 0 {
			index = rank / factorial
			rank %= factorial
		}
		if index >= uint64(remaining) {
			index %= uint64(remaining)
		}
		result = append(result, copyValues[index])
		copyValues = append(copyValues[:index], copyValues[index+1:]...)
	}
	return result
}

func unrankPermutationUint16(values []utls.SignatureScheme, rank uint64) []uint16 {
	converted := make([]uint16, len(values))
	for i, value := range values {
		converted[i] = uint16(value)
	}
	return unrankPermutation(converted, rank)
}

func factorialUint64(value int) uint64 {
	result := uint64(1)
	for i := 2; i <= value; i++ {
		result *= uint64(i)
	}
	return result
}

func uniqueExtensionSet(mask uint64) []uint16 {
	core := []uint16{0, 10, 11, 13, 16, 43, 45, 51}
	optional := []uint16{5, 18, 23, 35, 50, 65281}
	result := append([]uint16(nil), core...)
	for bit, value := range optional {
		if mask&(uint64(1)<<bit) != 0 {
			result = append(result, value)
		}
	}
	return result
}

// CacheKey changes when any handshake setting changes, even with the same name.
func (p *Profile) CacheKey() string {
	if p == nil {
		return "none"
	}
	data, _ := json.Marshal(struct {
		Profile *Profile
		Error   string
	}{p, p.ValidationError})
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
