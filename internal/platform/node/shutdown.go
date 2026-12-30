package node

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/platform/store"
)

// ReleaseLeases expires any leases left after this node's followers stop.
func (s *Service) ReleaseLeases(ctx context.Context) error {
	if s == nil {
		return nil
	}
	db := s.registry.DB
	postgres := store.IsPostgresDB(db)
	query := "UPDATE leases SET holder_node = '', expires_at_ms = " + Millis(postgres) + " WHERE holder_node = ?"
	if postgres {
		query = "WITH released AS (" + store.Bind(true, query) + " RETURNING id) " +
			"SELECT pg_notify('" + store.WatchLeaseChannel + "', current_schema()) FROM released"
	}
	_, err := db.ExecContext(ctx, query, s.registry.ID)
	return err
}
