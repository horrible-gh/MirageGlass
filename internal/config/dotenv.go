package config

import (
	"regexp"
	"strings"
)

// The grammar follows python-dotenv 0.21.0, which existing .env files were
// written for. Python's \s covers more characters than Go's, so the classes are
// spelled out.
const (
	inlineSpaceChars = ` \t\v\f\x1c-\x1f\x{85}\x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}`
	spaceChars       = `\r\n` + inlineSpaceChars
)

var (
	leadingSpaceRE  = regexp.MustCompile(`\A[` + spaceChars + `]*`)
	inlineSpaceRE   = regexp.MustCompile(`\A[` + inlineSpaceChars + `]*`)
	exportRE        = regexp.MustCompile(`\A(?:export[` + inlineSpaceChars + `]+)?`)
	quotedKeyRE     = regexp.MustCompile(`\A'([^']+)'`)
	unquotedKeyRE   = regexp.MustCompile(`\A([^=#` + spaceChars + `]+)`)
	singleQuotedRE  = regexp.MustCompile(`\A'((?:\\'|[^'])*)'`)
	doubleQuotedRE  = regexp.MustCompile(`\A"((?:\\"|[^"])*)"`)
	unquotedValueRE = regexp.MustCompile(`\A[^\r\n]*`)
	valueCommentRE  = regexp.MustCompile(`[` + spaceChars + `]+#.*`)
	commentRE       = regexp.MustCompile(`\A(?:[` + inlineSpaceChars + `]*#[^\r\n]*)?`)
	endOfLineRE     = regexp.MustCompile(`\A[` + inlineSpaceChars + `]*(?:\r\n|\n|\r|\z)`)
	restOfLineRE    = regexp.MustCompile(`\A[^\r\n]*(?:\r\n|\r|\n)?`)
	doubleEscapeRE  = regexp.MustCompile(`\\[\\'"abfnrtv]`)
	singleEscapeRE  = regexp.MustCompile(`\\[\\']`)
	variableRE      = regexp.MustCompile(`\$\{([^}:]*)(?::-([^}]*))?\}`)
)

var escapes = map[string]string{
	`\\`: `\`, `\'`: `'`, `\"`: `"`, `\a`: "\a", `\b`: "\b", `\f`: "\f",
	`\n`: "\n", `\r`: "\r", `\t`: "\t", `\v`: "\v",
}

// envValue separates "KEY=" (set to an empty string) from a bare "KEY" (unset).
type envValue struct {
	value string
	set   bool
}

// binding is one KEY=value statement and the byte offsets needed to edit it.
type binding struct {
	key    string
	keyEnd int
	envValue
	quote      byte
	valueStart int
	valueEnd   int
}

func isSpace(char rune) bool {
	switch {
	case char >= '\t' && char <= '\r', char >= 0x1c && char <= ' ',
		char == 0x85, char == 0xa0, char == 0x1680,
		char >= 0x2000 && char <= 0x200a,
		char == 0x2028, char == 0x2029, char == 0x202f, char == 0x205f, char == 0x3000:
		return true
	}
	return false
}

// parseEnv returns the statements that define a key. Comments, blank lines and
// malformed statements are skipped.
func parseEnv(text string) []binding {
	var bindings []binding
	for position := 0; position < len(text); {
		parsed, next, ok := parseBinding(text, position)
		if ok && parsed.key != "" {
			bindings = append(bindings, parsed)
		}
		position = next
	}
	return bindings
}

func parseBinding(text string, position int) (result binding, next int, ok bool) {
	// take advances over a match and returns its first group.
	take := func(pattern *regexp.Regexp) (string, bool) {
		match := pattern.FindStringSubmatchIndex(text[position:])
		if match == nil {
			return "", false
		}
		group := ""
		if len(match) > 2 && match[2] >= 0 {
			group = text[position+match[2] : position+match[3]]
		}
		position += match[1]
		return group, true
	}
	peek := func() byte {
		if position < len(text) {
			return text[position]
		}
		return 0
	}
	malformed := func() (binding, int, bool) {
		take(restOfLineRE)
		return binding{}, position, false
	}

	take(leadingSpaceRE)
	if position == len(text) {
		return binding{}, position, false
	}
	take(exportRE)
	if peek() != '#' {
		pattern := unquotedKeyRE
		if peek() == '\'' {
			pattern = quotedKeyRE
		}
		if result.key, ok = take(pattern); !ok {
			return malformed()
		}
	}
	result.keyEnd = position
	take(inlineSpaceRE)
	if peek() == '=' {
		position++
		take(inlineSpaceRE)
		result.set = true
		result.valueStart = position
		switch quote := peek(); quote {
		case '\'', '"':
			pattern, escape := singleQuotedRE, singleEscapeRE
			if quote == '"' {
				pattern, escape = doubleQuotedRE, doubleEscapeRE
			}
			value, matched := take(pattern)
			if !matched {
				return malformed()
			}
			value = strings.ReplaceAll(strings.ReplaceAll(value, "\r\n", "\n"), "\r", "\n")
			result.value = escape.ReplaceAllStringFunc(value, func(match string) string {
				return escapes[match]
			})
			result.quote = quote
			result.valueEnd = position
		default:
			line := unquotedValueRE.FindString(text[position:])
			result.value = strings.TrimRightFunc(valueCommentRE.ReplaceAllString(line, ""), isSpace)
			result.valueEnd = position + len(result.value)
			position += len(line)
		}
	}
	take(commentRE)
	if _, matched := take(endOfLineRE); !matched {
		return malformed()
	}
	return result, position, true
}

// resolveEnv parses the text and expands ${NAME} and ${NAME:-default}. Exported
// variables win over values defined earlier in the file. Like python-dotenv, it
// compares names exactly, also on Windows, where exported names are upper case.
func resolveEnv(text string, exported environment) map[string]envValue {
	values := map[string]envValue{}
	for _, statement := range parseEnv(text) {
		resolved := statement.envValue
		resolved.value = variableRE.ReplaceAllStringFunc(statement.value, func(match string) string {
			groups := variableRE.FindStringSubmatch(match)
			if value, ok := exported[groups[1]]; ok {
				return value
			}
			if earlier, ok := values[groups[1]]; ok {
				return earlier.value
			}
			return groups[2]
		})
		values[statement.key] = resolved
	}
	return values
}

// fileEnvironment returns the variables the text adds to the environment.
func fileEnvironment(text string, exported environment) environment {
	resolved := resolveEnv(text, exported)
	values := environment{}
	for name, statement := range decidingStatements(text) {
		if statement.set {
			values[name] = resolved[statement.key].value
		}
	}
	return values
}

// decidingStatements returns the statement that decides each variable. The last
// one wins among those that spell the name the same. Where names ignore case,
// python-dotenv then applies one spelling after the other without overriding,
// so the first spelling that has a value wins.
func decidingStatements(text string) map[string]binding {
	statements := parseEnv(text)
	last := map[string]binding{}
	for _, statement := range statements {
		last[statement.key] = statement
	}
	deciding := map[string]binding{}
	for _, statement := range statements {
		name, candidate := envName(statement.key), last[statement.key]
		if current, ok := deciding[name]; !ok || (!current.set && candidate.set) {
			deciding[name] = candidate
		}
	}
	return deciding
}

// setEnvValue replaces the value of the statement that decides the key, or
// appends one. Everything else in the text stays byte for byte the same.
func setEnvValue(text, key, value string) string {
	target, found := decidingStatements(text)[envName(key)]
	switch {
	case !found:
		newline := "\n"
		if strings.Contains(text, "\r\n") {
			newline = "\r\n"
		}
		if text != "" && !strings.HasSuffix(text, "\n") && !strings.HasSuffix(text, "\r") {
			text += newline
		}
		return text + key + "=" + value + newline
	case !target.set:
		// Quotes keep a comment that directly follows the key out of the value.
		return text[:target.keyEnd] + "='" + value + "'" + text[target.keyEnd:]
	case target.quote != 0:
		quote := string(target.quote)
		return text[:target.valueStart] + quote + value + quote + text[target.valueEnd:]
	default:
		return text[:target.valueStart] + value + text[target.valueEnd:]
	}
}
