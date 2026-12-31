/*
Copyright (c) 2023-2026 Microbus LLC and various contributors

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

	http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package smtpingress

import (
	"net/mail"
	"strings"

	"github.com/go-letters/letters"
)

// emailParser parses messages, accepting address headers that are malformed.
var emailParser = letters.NewEmailParser(
	letters.WithSenderHeaderParser(parseAddressHeader),
	letters.WithFromHeaderParser(parseAddressListHeader),
	letters.WithReplyToHeaderParser(parseAddressListHeader),
	letters.WithToHeaderParser(parseAddressListHeader),
	letters.WithCcHeaderParser(parseAddressListHeader),
	letters.WithBccHeaderParser(parseAddressListHeader),
	letters.WithResentSenderHeaderParser(parseAddressHeader),
	letters.WithResentFromHeaderParser(parseAddressListHeader),
	letters.WithResentToHeaderParser(parseAddressListHeader),
	letters.WithResentCcHeaderParser(parseAddressListHeader),
	letters.WithResentBccHeaderParser(parseAddressListHeader),
)

// parseAddressHeader parses a header of a single address, which need not be well-formed.
func parseAddressHeader(header mail.Header, name string) (*mail.Address, error) {
	address, err := letters.ParseAddressHeader(header, name)
	if err != nil {
		return parseAddress(strings.Join(header[name], ", ")), nil
	}
	return address, nil
}

// parseAddressListHeader parses a header of a list of addresses, which need not be well-formed.
func parseAddressListHeader(header mail.Header, name string) ([]*mail.Address, error) {
	addresses, err := letters.ParseAddressListHeader(header, name)
	if err == nil {
		return addresses, nil
	}
	addresses = nil
	for _, entry := range splitAddresses(strings.Join(header[name], ", ")) {
		addresses = append(addresses, parseAddress(entry))
	}
	return addresses, nil
}

// parseAddress parses an address, which need not be well-formed. One with no valid address in it is returned as the
// name, with an empty address.
func parseAddress(entry string) *mail.Address {
	address := parseStrict(entry)
	if address != nil {
		return address
	}
	// A name often holds characters that it should have quoted, as in: user@host <user@host>
	bracket := strings.LastIndexByte(entry, '<')
	if bracket >= 0 {
		address = parseStrict(entry[bracket:])
		if address != nil {
			address.Name = strings.Trim(letters.ParseStringHeader(entry[:bracket]), "\" ")
			return address
		}
	}
	return &mail.Address{Name: letters.ParseStringHeader(entry)}
}

// parseStrict parses a well-formed address, and returns nil for any other.
func parseStrict(entry string) *mail.Address {
	address, err := letters.ParseAddressHeader(mail.Header{"": {entry}}, "")
	if err != nil {
		return nil
	}
	return address
}

// splitAddresses splits a list at its commas, other than those in quotes, comments or angle brackets, and drops empty
// entries.
func splitAddresses(list string) (entries []string) {
	quoted, bracketed, escaped := false, false, false
	comments := 0 // Comments nest
	start := 0
	for i := 0; i <= len(list); i++ {
		if i < len(list) {
			switch c := list[i]; {
			case escaped:
				escaped = false
				continue
			case (quoted || comments > 0) && c == '\\':
				escaped = true
				continue
			case !quoted && c == '(':
				comments++
				continue
			case comments > 0:
				if c == ')' {
					comments--
				}
				continue
			case c == '"':
				quoted = !quoted
				continue
			case !quoted && (c == '<' || c == '>'):
				bracketed = c == '<'
				continue
			case c != ',' || quoted || bracketed:
				continue
			}
		}
		entry := strings.TrimSpace(list[start:i])
		if entry != "" {
			entries = append(entries, entry)
		}
		start = i + 1
	}
	return entries
}
