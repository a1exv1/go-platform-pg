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

// EnvDefaults — значения по умолчанию libpq для параметров, которые pgx
// иначе взял бы из переменных PG*. Явный ключ в строке подключения
// перекрывает переменную окружения; RuntimeParams (PGOPTIONS, PGTZ,
// PGAPPNAME) вызывающий заменяет сам после разбора.
func EnvDefaults() []KV {
	return []KV{
		{Key: "sslcert", Value: ""},
		{Key: "sslkey", Value: ""},
		{Key: "sslpassword", Value: ""},
		{Key: "sslcertmode", Value: "allow"},
		{Key: "sslsni", Value: "1"},
		{Key: "sslnegotiation", Value: "postgres"},
		{Key: "passfile", Value: ""},
		{Key: "target_session_attrs", Value: "any"},
		{Key: "channel_binding", Value: "prefer"},
		{Key: "require_auth", Value: ""},
		{Key: "min_protocol_version", Value: "3.0"},
		{Key: "max_protocol_version", Value: "3.0"},
	}
}
