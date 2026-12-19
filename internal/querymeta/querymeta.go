// Package querymeta извлекает имя запроса из комментария sqlc.
package querymeta

import "strings"

// Name возвращает имя запроса из первого непустого фрагмента текста:
// "-- name: GetOrder :one" или "/* name: GetOrder :one */". Имя состоит из
// [A-Za-z0-9_] и за ним идёт команда sqlc (":one", ":many" и т. д.). Иначе
// — пустая строка. Работает без аллокаций.
func Name(sql string) string {
	s := strings.TrimLeft(sql, " \t\r\n")
	var body string
	switch {
	case strings.HasPrefix(s, "--"):
		body = s[2:]
		if i := strings.IndexByte(body, '\n'); i >= 0 {
			body = body[:i]
		}
	case strings.HasPrefix(s, "/*"):
		i := strings.Index(s, "*/")
		if i < 0 {
			return ""
		}
		body = s[2:i]
	default:
		return ""
	}
	body = strings.TrimSpace(body)
	body, ok := strings.CutPrefix(body, "name:")
	if !ok {
		return ""
	}
	body = strings.TrimLeft(body, " \t")
	end := 0
	for end < len(body) && isIdent(body[end]) {
		end++
	}
	name, rest := body[:end], body[end:]
	if name == "" || len(rest) == 0 || (rest[0] != ' ' && rest[0] != '\t') {
		return ""
	}
	if !strings.HasPrefix(strings.TrimLeft(rest, " \t"), ":") {
		return ""
	}
	return name
}

func isIdent(c byte) bool {
	return c == '_' || ('0' <= c && c <= '9') || ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z')
}
