package services

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

var (
	// A variable a start command names, after its $
	startVariable = regexp.MustCompile(`^(?:\{([A-Za-z_][A-Za-z0-9_]*)\}|([A-Za-z_][A-Za-z0-9_]*))`)
	// One it sets for itself, as only a shell takes it
	startAssignment = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
)

// startArgs are the words of a start command, as a container's args take them. Spaces, quotes, backslashes and variables mean
// what they do in a shell, and whatever else needs one is an error, which continues the command's name. A variable is left for
// Kubernetes to fill in, as $(NAME), so its value stays in its Secret, and any other $ is doubled, which it takes for one
// (k8s.io/api/core/v1, Container.Args, and tried on 1.37 with a Secret's, 2026-12-27).
func startArgs(command string) ([]string, error) {
	var args []string
	var word strings.Builder
	// quote is the one it's inside, 0 outside any, and inWord whether a word has begun, as an empty one in quotes has
	quote, inWord := byte(0), false
	for i := 0; i < len(command); i++ {
		c := command[i]
		next := command[i+1:]
		switch {
		case quote == '\'' && c != '\'':
			if c == '$' {
				word.WriteByte('$')
			}
			word.WriteByte(c)
		case c == quote:
			quote = 0
		case quote == 0 && (c == '\'' || c == '"'):
			quote, inWord = c, true
		case c == '\\' && next != "" && (quote == 0 || strings.IndexByte("\"\\$`\n", next[0]) >= 0):
			i++
			// At the end of a line, it goes on to the next
			if next[0] == '\n' {
				continue
			}
			if next[0] == '$' {
				word.WriteByte('$')
			}
			word.WriteByte(next[0])
			inWord = true
		case c == '`' || c == '$' && strings.HasPrefix(next, "("):
			return nil, needsShell(command[i : i+1])
		case c == '$':
			if m := startVariable.FindStringSubmatch(next); m != nil {
				word.WriteString("$(" + m[1] + m[2] + ")")
				i += len(m[0])
			} else {
				word.WriteString("$$")
			}
			inWord = true
		case quote == 0 && strings.IndexByte(" \t\r\n", c) >= 0:
			if inWord {
				args = append(args, word.String())
				word.Reset()
				inWord = false
			}
		case quote == 0 && strings.IndexByte("|&;<>()", c) >= 0:
			return nil, needsShell(command[i : i+1])
		default:
			word.WriteByte(c)
			inWord = true
		}
	}
	if quote != 0 {
		return nil, fmt.Errorf("has a %c that isn't closed", quote)
	}
	if inWord {
		args = append(args, word.String())
	}
	if len(args) > 0 && startAssignment.MatchString(args[0]) {
		return nil, errors.New("can't set a variable itself: add it to the service's variables")
	}
	return args, nil
}

func needsShell(what string) error {
	return fmt.Errorf("needs a shell for %s: put sh -c '…' around the command, or quotes around %s to pass it on as it is", what, what)
}
