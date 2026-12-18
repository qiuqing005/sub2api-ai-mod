package repository

import (
	"context"
	"fmt"
	"maps"

	entsql "entgo.io/ent/dialect/sql"
	"github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/account"
	"github.com/Wei-Shaw/sub2api/ent/tlsfingerprintprofile"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

// The caller holds the account row lock and commits the template and account
// binding together. Ownership survives disabling TLS and cannot be imported
// from another account's extra JSON.
func ensureAccountTLSProfile(ctx context.Context, client *ent.Client, a *service.Account) error {
	if !a.IsTLSFingerprintEnabled() {
		return nil
	}
	owned, err := client.TLSFingerprintProfile.Query().Where(tlsfingerprintprofile.OwnerAccountIDEQ(a.ID)).Only(ctx)
	if err != nil && !ent.IsNotFound(err) {
		return err
	}
	if owned == nil {
		var base *tlsfingerprint.Profile
		if id := a.GetTLSFingerprintProfileID(); id > 0 {
			selected, err := client.TLSFingerprintProfile.Get(ctx, id)
			if err != nil && !ent.IsNotFound(err) {
				return err
			}
			if selected != nil && selected.OwnerAccountID == nil {
				base = (&tlsFingerprintProfileRepository{}).toModel(selected).ToTLSProfile()
			}
		}
		p := tlsfingerprint.ForAccountUniqueVariant(base, a.ID)
		if p.ValidationError != "" {
			return fmt.Errorf("cannot create account TLS profile: %s", p.ValidationError)
		}
		owned, err = client.TLSFingerprintProfile.Create().
			SetOwnerAccountID(a.ID).
			SetName(fmt.Sprintf("account-%d-%s", a.ID, p.CacheKey()[:12])).
			SetDescription("Automatically managed account TLS profile").
			SetEnableGrease(p.EnableGREASE).
			SetCipherSuites(p.CipherSuites).SetCurves(p.Curves).
			SetPointFormats(p.PointFormats).SetSignatureAlgorithms(p.SignatureAlgorithms).
			SetAlpnProtocols(p.ALPNProtocols).SetSupportedVersions(p.SupportedVersions).
			SetKeyShareGroups(p.KeyShareGroups).SetPskModes(p.PSKModes).SetExtensions(p.Extensions).
			Save(ctx)
		if err != nil {
			return err
		}
	}
	a.Extra = maps.Clone(a.Extra)
	if a.Extra == nil {
		a.Extra = map[string]any{}
	}
	a.Extra["tls_fingerprint_profile_id"] = owned.ID
	return nil
}

func accountTLSExtraChanged(extra map[string]any) bool {
	_, enabled := extra["enable_tls_fingerprint"]
	_, profile := extra["tls_fingerprint_profile_id"]
	return enabled || profile
}

// Backfill only accounts without a managed binding. Each short transaction
// locks one account, so existing installations do not require a table lock.
func (r *tlsFingerprintProfileRepository) EnsureAccountProfiles(ctx context.Context) error {
	var after int64
	for {
		accounts, err := r.client.Account.Query().Where(account.IDGT(after),
			account.TypeIn(service.AccountTypeOAuth, service.AccountTypeSetupToken), account.ParentAccountIDIsNil(), func(s *entsql.Selector) {
				s.Where(entsql.ExprP(s.C(account.FieldExtra) + "->>'enable_tls_fingerprint' = 'true' AND NOT EXISTS (SELECT 1 FROM tls_fingerprint_profiles p WHERE p.owner_account_id = " + s.C(account.FieldID) + " AND p.id::text = " + s.C(account.FieldExtra) + "->>'tls_fingerprint_profile_id')"))
			}).Order(account.ByID()).Limit(100).
			Select(account.FieldID, account.FieldPlatform, account.FieldType, account.FieldExtra).All(ctx)
		if err != nil {
			return err
		}
		if len(accounts) == 0 {
			return nil
		}
		for _, row := range accounts {
			after = row.ID
			if !accountEntityToService(row).IsTLSFingerprintEnabled() {
				continue
			}
			if err := r.ensureAccountProfile(ctx, row.ID); err != nil {
				return err
			}
		}
	}
}

func (r *tlsFingerprintProfileRepository) ensureAccountProfile(ctx context.Context, id int64) error {
	tx, err := r.client.Tx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	row, err := tx.Client().Account.Query().Where(account.IDEQ(id)).ForUpdate().Only(ctx)
	if ent.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	a := accountEntityToService(row)
	before := a.GetTLSFingerprintProfileID()
	if err := ensureAccountTLSProfile(ctx, tx.Client(), a); err != nil {
		return err
	}
	if before != a.GetTLSFingerprintProfileID() {
		if _, err := tx.Client().Account.UpdateOneID(id).SetExtra(a.Extra).Save(ctx); err != nil {
			return err
		}
		if err := enqueueSchedulerOutbox(ctx, tx.Client(), service.SchedulerOutboxEventAccountChanged, &id, nil, nil); err != nil {
			return err
		}
	}
	return tx.Commit()
}
