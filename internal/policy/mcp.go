package policy

import (
	"fmt"
	"strings"
)

// ValidateMCPServerName keeps the normalized server component unambiguous in
// permission prefixes such as mcp__github__*.
func ValidateMCPServerName(name string) error {
	part := MCPNamePart(name)
	if part == "" {
		return fmt.Errorf("%w: empty server name", ErrInvalidMCPServerName)
	}
	if strings.Contains(part, "__") || strings.HasSuffix(part, "_") {
		return fmt.Errorf("%w: normalized server name must not contain __ or end in _", ErrInvalidMCPServerName)
	}
	return nil
}

// MCPNamePart is s as a part of an MCP tool name: every character outside
// [A-Za-z0-9_-] replaced by "_".
func MCPNamePart(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'A' && r <= 'Z', r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_', r == '-':
			return r
		}
		return '_'
	}, s)
}
