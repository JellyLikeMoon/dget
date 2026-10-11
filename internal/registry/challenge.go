package registry

import (
	"fmt"
	"strings"
)

const maxChallengeBytes = 64 << 10

type Challenge struct {
	Scheme     string
	Parameters map[string]string
}

func parseChallenges(values []string) ([]Challenge, error) {
	total := 0
	var challenges []Challenge
	for _, value := range values {
		total += len(value)
		if total > maxChallengeBytes {
			return nil, fmt.Errorf("authentication challenge headers exceed %d bytes", maxChallengeBytes)
		}
		parser := challengeParser{input: value}
		parsed, err := parser.parse()
		if err != nil {
			return nil, err
		}
		challenges = append(challenges, parsed...)
	}
	return challenges, nil
}

type challengeParser struct {
	input string
	at    int
}

func (p *challengeParser) parse() ([]Challenge, error) {
	if err := p.validateCharacters(); err != nil {
		return nil, err
	}

	var result []Challenge
	for {
		p.skipWhitespace()
		if p.at == len(p.input) {
			return result, nil
		}

		scheme, ok := p.readToken()
		if !ok {
			return nil, p.errorf("expected authentication scheme")
		}
		if p.at == len(p.input) || !isWhitespace(p.input[p.at]) {
			return nil, p.errorf("expected whitespace after authentication scheme")
		}
		p.skipWhitespace()

		challenge := Challenge{
			Scheme:     strings.ToLower(scheme),
			Parameters: make(map[string]string),
		}
		for {
			key, ok := p.readToken()
			if !ok {
				return nil, p.errorf("expected authentication parameter")
			}
			key = strings.ToLower(key)
			p.skipWhitespace()
			if p.at == len(p.input) || p.input[p.at] != '=' {
				return nil, p.errorf("expected '=' after authentication parameter %q", key)
			}
			p.at++
			p.skipWhitespace()

			value, err := p.readParameterValue()
			if err != nil {
				return nil, err
			}
			if _, duplicate := challenge.Parameters[key]; duplicate {
				return nil, p.errorf("duplicate authentication parameter %q", key)
			}
			challenge.Parameters[key] = value
			p.skipWhitespace()

			if p.at == len(p.input) {
				break
			}
			if p.input[p.at] != ',' {
				return nil, p.errorf("expected ',' after authentication parameter %q", key)
			}
			p.at++
			p.skipWhitespace()
			if p.at == len(p.input) {
				return nil, p.errorf("trailing comma in authentication challenge")
			}

			next := p.at
			if _, ok := p.readToken(); !ok {
				return nil, p.errorf("expected parameter or authentication scheme after comma")
			}
			p.skipWhitespace()
			isParameter := p.at < len(p.input) && p.input[p.at] == '='
			p.at = next
			if !isParameter {
				break
			}
		}

		if err := validateChallenge(challenge); err != nil {
			return nil, err
		}
		result = append(result, challenge)
	}
}

func (p *challengeParser) readParameterValue() (string, error) {
	if p.at == len(p.input) {
		return "", p.errorf("missing authentication parameter value")
	}
	if p.input[p.at] != '"' {
		value, ok := p.readToken()
		if !ok {
			return "", p.errorf("invalid authentication parameter value")
		}
		return value, nil
	}

	p.at++
	var value strings.Builder
	for p.at < len(p.input) {
		current := p.input[p.at]
		p.at++
		switch current {
		case '"':
			return value.String(), nil
		case '\\':
			if p.at == len(p.input) {
				return "", p.errorf("unterminated escape in quoted authentication parameter")
			}
			value.WriteByte(p.input[p.at])
			p.at++
		default:
			value.WriteByte(current)
		}
	}
	return "", p.errorf("unterminated quoted authentication parameter")
}

func (p *challengeParser) readToken() (string, bool) {
	start := p.at
	for p.at < len(p.input) && isTokenCharacter(p.input[p.at]) {
		p.at++
	}
	return p.input[start:p.at], p.at > start
}

func (p *challengeParser) skipWhitespace() {
	for p.at < len(p.input) && isWhitespace(p.input[p.at]) {
		p.at++
	}
}

func (p *challengeParser) validateCharacters() error {
	for index := 0; index < len(p.input); index++ {
		value := p.input[index]
		if value < 0x20 && value != '\t' || value == 0x7f {
			p.at = index
			return p.errorf("control character in authentication challenge")
		}
	}
	return nil
}

func (p *challengeParser) errorf(format string, arguments ...interface{}) error {
	return fmt.Errorf("parse authentication challenge at byte %d: %s", p.at, fmt.Sprintf(format, arguments...))
}

func validateChallenge(challenge Challenge) error {
	switch challenge.Scheme {
	case "bearer", "basic":
		if challenge.Parameters["realm"] == "" {
			return fmt.Errorf("%s authentication challenge is missing realm", challenge.Scheme)
		}
	}
	return nil
}

func isWhitespace(value byte) bool {
	return value == ' ' || value == '\t'
}

func isTokenCharacter(value byte) bool {
	if value >= 'a' && value <= 'z' || value >= 'A' && value <= 'Z' ||
		value >= '0' && value <= '9' {
		return true
	}
	switch value {
	case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~':
		return true
	default:
		return false
	}
}
