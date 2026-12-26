package server

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"

	"github.com/zeyrie/gokit/clock"
	"github.com/zeyrie/gokit/ids"
	"github.com/zeyrie/gokit/mail"

	"github.com/zeyrie/quiver/internal/auth"
	"github.com/zeyrie/quiver/internal/authkeys"
	"github.com/zeyrie/quiver/internal/config"
	"github.com/zeyrie/quiver/internal/domain/library"
	"github.com/zeyrie/quiver/internal/domain/machines"
	"github.com/zeyrie/quiver/internal/events"
	"github.com/zeyrie/quiver/internal/keyring"
	"github.com/zeyrie/quiver/internal/store"
)

// masterKeyVersion is the version of QUIVER_MASTER_KEY until `admin rotate-master-key` exists.
const masterKeyVersion = 1

// NewMaster returns the server-side auth keys for the configured master key.
func NewMaster(cfg *config.Config) (*authkeys.Master, error) {
	if !cfg.MasterKey.IsSet() {
		return nil, errors.New("server: a master key is required (" + config.EnvMasterKey + " or " + config.EnvMasterKeyFile + ")")
	}
	kek := cfg.MasterKey.Bytes()
	defer clear(kek)
	return authkeys.New(authkeys.Key{Version: masterKeyVersion, Bytes: kek})
}

// NewMailer returns the OpenShip driver when an API key is set. Otherwise, in development only, a driver that writes
// emails (sign-in links included) to the log.
func NewMailer(cfg *config.Config, logger *slog.Logger) (mail.Mailer, error) {
	if cfg.Mail.SendsEmail() {
		m, err := mail.NewOpenShip(mail.OpenShipOptions{
			BaseURL: cfg.Mail.OpenShipBaseURL,
			APIKey:  cfg.Mail.OpenShipAPIKey.Reveal(),
			Sender:  mail.Sender{Address: cfg.Mail.From, Name: cfg.Mail.FromName},
		})
		if err != nil {
			return nil, fmt.Errorf("server: mail: %w", err)
		}
		return m, nil
	}
	if !cfg.Dev {
		return nil, errors.New("server: " + config.EnvOpenShipAPIKey + " is required outside development (" + config.EnvDev + "=1)")
	}
	logger.Warn("email is not set up: sign-in links are written to this log (development only)")
	return mail.NewLog(mail.LogOptions{Logger: logger})
}

// NewAuth returns the sign-in service. It refuses a master key that can't unwrap the stored user keys. Admin commands
// pass a nil mailer: they print links instead of sending them.
func NewAuth(ctx context.Context, cfg *config.Config, logger *slog.Logger, st *store.Store, mailer mail.Mailer) (*auth.Service, error) {
	v, err := NewMaster(cfg)
	if err != nil {
		return nil, err
	}
	c := clock.System{}
	keys := keyring.New(v, c)
	if err := keys.Check(ctx, st.Q); err != nil {
		return nil, err
	}
	recorder := events.NewRecorder(c)
	lib := library.New(st, recorder, ids.V7{}, c)
	return auth.New(auth.Options{
		Store: st, Clock: c, IDs: ids.V7{}, Random: rand.Reader, Events: recorder,
		Keys: keys, PublicURL: cfg.PublicURL, Mailer: mailer, Logger: logger,
		NewAccount: lib.CreateAccountProfile,
	})
}

// NewMachines returns the enrollment and machine service.
func NewMachines(st *store.Store) (*machines.Service, error) {
	c := clock.System{}
	return machines.New(machines.Options{Store: st, Events: events.NewRecorder(c), IDs: ids.V7{}, Clock: c, Random: rand.Reader})
}
