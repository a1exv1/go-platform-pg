// Package connstr собирает строку подключения libpq в формате key='value'.
package connstr

import "strings"

// KV — ключ и значение строки подключения.
type KV struct {
	Key   string
	Value string
}

// Build собирает строку key='value' через пробел. Значение всегда в
// кавычках, апостроф и обратная косая черта экранируются: пустое значение
// без кавычек pgconn понял бы как начало следующего ключа.
func Build(kvs []KV) string {
	var b strings.Builder
	for i, kv := range kvs {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(kv.Key)
		b.WriteString("='")
		for _, r := range kv.Value {
			if r == '\'' || r == '\\' {
				b.WriteByte('\\')
			}
			b.WriteRune(r)
		}
		b.WriteByte('\'')
	}
	return b.String()
}
