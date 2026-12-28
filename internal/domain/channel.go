package domain

import (
	"regexp"
	"time"
)

// Channel is a named delivery route of a Project, bound to one Provider. Its
// JSON is the read form, which the API answers and the audit_log stores: never
// the Project, the credentials nor whether they are readable.
type Channel struct {
	Project              string         `json:"-"`
	Name                 string         `json:"name"`
	Provider             string         `json:"provider"`
	AddressLabel         string         `json:"address_label"`
	Settings             map[string]any `json:"settings"`
	Credentials          map[string]any `json:"-"`          // in clear; nil when Unreadable
	RateLimit            *float64       `json:"rate_limit"` // req/s per replica; nil is unlimited
	CredentialsUpdatedAt time.Time      `json:"credentials_updated_at"`
	CreatedAt            time.Time      `json:"created_at"`
	UpdatedAt            time.Time      `json:"updated_at"`
	// Unreadable: no credentials key decrypts the stored credentials.
	Unreadable bool `json:"-"`
}

var (
	channelName  = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)
	addressLabel = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
)

// ValidChannelName says whether name may name a Channel.
func ValidChannelName(name string) bool { return channelName.MatchString(name) }

// ValidAddressLabel says whether label may be an Address label: an identifier,
// for {{.recipient.addresses.e-mail}} does not compile.
func ValidAddressLabel(label string) bool { return addressLabel.MatchString(label) }
