package tenancy

import (
	"database/sql/driver"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Key types that Config.KeyType (TENANCY_KEY_TYPE) accepts.
const (
	// IntKey stores tenant keys as auto-incrementing big integers.
	IntKey = "int"
	// UUIDKey stores tenant keys as UUIDs, generated as version 7 UUIDs when
	// a tenant is created without one.
	UUIDKey = "uuid"
	// StringKey stores tenant keys as strings of up to 255 characters, such
	// as a slug, which must be given when a tenant is created.
	StringKey = "string"
)

// Key is a tenant's primary key. It holds an int64 for [IntKey] tables and a
// string for [UUIDKey] and [StringKey] tables, so it binds to the database
// as the column's own type, and two keys for the same tenant compare equal
// with ==. The zero Key is no tenant.
type Key struct {
	v any
}

// IntID returns the Key of a tenant whose key is an integer.
func IntID(id int64) Key { return Key{v: id} }

// StringID returns the Key of a tenant whose key is a UUID or a string.
func StringID(id string) Key { return Key{v: id} }

// ParseKey parses text as a key of keyType ([IntKey], [UUIDKey], or
// [StringKey]), such as a key read from a header or a route parameter.
func ParseKey(keyType, text string) (Key, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return Key{}, errors.New("tenancy: the tenant key is empty")
	}
	switch keyType {
	case IntKey, "":
		id, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			return Key{}, fmt.Errorf("tenancy: %q isn't an integer tenant key", text)
		}
		return IntID(id), nil
	case UUIDKey, StringKey:
		return StringID(text), nil
	}

	return Key{}, fmt.Errorf("tenancy: %q isn't a key type: use int, uuid, or string", keyType)
}

// keyOf converts id, which may be a Key, an integer, a string, or a type
// with a String method (such as uuid.UUID), to a Key of keyType.
func keyOf(keyType string, id any) (Key, error) {
	switch id := id.(type) {
	case Key:
		if id.IsZero() {
			return Key{}, errors.New("tenancy: the tenant key is empty")
		}
		return id, nil
	case *Key:
		if id == nil {
			return Key{}, errors.New("tenancy: the tenant key is empty")
		}
		return keyOf(keyType, *id)
	case int64:
		return keyOf(keyType, strconv.FormatInt(id, 10))
	case int:
		return keyOf(keyType, strconv.Itoa(id))
	case int32:
		return keyOf(keyType, strconv.FormatInt(int64(id), 10))
	case uint64:
		return keyOf(keyType, strconv.FormatUint(id, 10))
	case string:
		return ParseKey(keyType, id)
	case fmt.Stringer:
		return ParseKey(keyType, id.String())
	}

	return Key{}, fmt.Errorf("tenancy: a %T can't be a tenant key", id)
}

// IsZero reports whether k is the zero Key, which names no tenant.
func (k Key) IsZero() bool { return k.v == nil }

// String returns the key as text, such as "42" or a UUID.
func (k Key) String() string {
	switch v := k.v.(type) {
	case int64:
		return strconv.FormatInt(v, 10)
	case string:
		return v
	}

	return ""
}

// Int64 returns the key as an integer, and reports whether it is one.
func (k Key) Int64() (int64, bool) {
	v, ok := k.v.(int64)

	return v, ok
}

// Raw returns the key as the column holds it: an int64, a string, or nil
// for the zero Key. Pass it to queries and to models' tenant_id fields.
func (k Key) Raw() any { return k.v }

// Value implements [driver.Valuer], so a Key binds as an int64 or a string.
func (k Key) Value() (driver.Value, error) { return k.v, nil }

// Scan implements [database/sql.Scanner] for integer, text, and UUID
// columns.
func (k *Key) Scan(src any) error {
	switch src := src.(type) {
	case nil:
		k.v = nil
	case int64:
		k.v = src
	case int32:
		k.v = int64(src)
	case string:
		k.v = src
	case []byte:
		k.v = string(src)
	case [16]byte:
		k.v = fmt.Sprintf("%x-%x-%x-%x-%x", src[0:4], src[4:6], src[6:8], src[8:10], src[10:16])
	default:
		return fmt.Errorf("tenancy: a tenant key can't be read from a %T", src)
	}

	return nil
}

// MarshalJSON writes an integer key as a JSON number and any other key as a
// JSON string.
func (k Key) MarshalJSON() ([]byte, error) {
	switch v := k.v.(type) {
	case int64:
		return []byte(strconv.FormatInt(v, 10)), nil
	case string:
		return []byte(strconv.Quote(v)), nil
	}

	return []byte("null"), nil
}

// UnmarshalJSON reads a key that [Key.MarshalJSON] wrote.
func (k *Key) UnmarshalJSON(data []byte) error {
	text := strings.TrimSpace(string(data))
	switch {
	case text == "null":
		k.v = nil
	case strings.HasPrefix(text, `"`):
		s, err := strconv.Unquote(text)
		if err != nil {
			return fmt.Errorf("tenancy: %s isn't a tenant key", text)
		}
		k.v = s
	default:
		id, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			return fmt.Errorf("tenancy: %s isn't a tenant key", text)
		}
		k.v = id
	}

	return nil
}
