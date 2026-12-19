package pg

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"github.com/a1exv1/go-platform-core/config"
)

// Credentials — учётные данные одного соединения.
type Credentials struct {
	// User — имя пользователя. Пусто — Config.User.
	User string
	// Password — пароль.
	Password config.Secret
}

// CredentialsFunc вызывается при каждом новом соединении пула, в том
// числе при фоновом пополнении: тогда ctx не несёт значений запроса, и
// зависимости передаются замыканием. Функция стоит на пути подключения:
// кешировать значение до истечения срока — её обязанность. Ошибка
// функции становится ошибкой соединения pg: credentials: …; секрет в
// текст ошибки класть нельзя.
type CredentialsFunc func(ctx context.Context) (Credentials, error)

var errEmptyUser = errors.New("pg: credentials: empty user")

// connState помнит результат последней попытки открыть соединение и
// пишет в лог одно событие на смену состояния.
type connState struct {
	log *slog.Logger

	mu  sync.Mutex
	err error
}

// recordConnect запоминает результат попытки соединения.
func (s *connState) recordConnect(ctx context.Context, err error) {
	s.mu.Lock()
	wasFailing := s.err != nil
	s.err = err
	s.mu.Unlock()
	switch {
	case err != nil && !wasFailing:
		s.log.LogAttrs(ctx, slog.LevelWarn, "pg: new connections are failing", slog.String("error", err.Error()))
	case err == nil && wasFailing:
		s.log.LogAttrs(ctx, slog.LevelInfo, "pg: new connections restored")
	}
}

// lastErr возвращает ошибку последней попытки или nil.
func (s *connState) lastErr() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

// errorf оборачивает ошибку поставщика.
func credentialsError(err error) error {
	return fmt.Errorf("pg: credentials: %w", err)
}
