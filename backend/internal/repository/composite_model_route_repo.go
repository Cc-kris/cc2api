package repository

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
)

// One store is shared by management and the gateway's read-only resolver.
type compositeModelRouteRepository struct{ db *sql.DB }

func NewCompositeModelRouteRepository(db *sql.DB) service.CompositeModelRouteStore {
	return &compositeModelRouteRepository{db: db}
}

func ProvideCompositeModelRouteReader(store service.CompositeModelRouteStore) service.CompositeModelRouteRepository {
	return store
}

const compositeRouteColumns = `r.id, r.group_id, r.public_model, r.match_type, r.target_platform,
 r.upstream_model, r.endpoint, r.priority, r.enabled, COALESCE(r.notes, '')`

type compositeRouteScanner interface{ Scan(...any) error }

func scanCompositeRoute(row compositeRouteScanner, route *service.CompositeModelRoute) error {
	return row.Scan(&route.ID, &route.GroupID, &route.PublicModel, &route.MatchType, &route.TargetPlatform,
		&route.UpstreamModel, &route.Endpoint, &route.Priority, &route.Enabled, &route.Notes)
}

func (r *compositeModelRouteRepository) ListByGroup(ctx context.Context, groupID int64, includeDisabled bool) ([]service.CompositeModelRoute, error) {
	var liveGroupID int64
	if err := r.db.QueryRowContext(ctx, `SELECT id FROM groups WHERE id = $1 AND deleted_at IS NULL`, groupID).Scan(&liveGroupID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, service.ErrGroupNotFound
		}
		return nil, err
	}
	rows, err := r.db.QueryContext(ctx, `SELECT `+compositeRouteColumns+`
 FROM composite_model_routes r JOIN groups g ON g.id = r.group_id
 WHERE r.group_id = $1 AND r.deleted_at IS NULL AND g.deleted_at IS NULL
 AND g.platform = 'composite' AND ($2 OR r.enabled) ORDER BY r.priority, r.id`, groupID, includeDisabled)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	routes := make([]service.CompositeModelRoute, 0)
	for rows.Next() {
		var route service.CompositeModelRoute
		if err := scanCompositeRoute(rows, &route); err != nil {
			return nil, err
		}
		routes = append(routes, route)
	}
	return routes, rows.Err()
}

func compositeRoutePersistenceError(err error) error {
	var pg *pq.Error
	if errors.As(err, &pg) && pg.Code == "23505" {
		return service.ErrCompositeRouteExists
	}
	return err
}

// Mutations lock the live owning group using the existing group-deletion
// protocol. The single SQL statement holds that lock through its write.
func (r *compositeModelRouteRepository) Create(ctx context.Context, route *service.CompositeModelRoute) error {
	err := r.db.QueryRowContext(ctx, `WITH live_group AS (
 SELECT id FROM groups WHERE id=$1 AND deleted_at IS NULL AND platform='composite' FOR SHARE
 ) INSERT INTO composite_model_routes
 (group_id, public_model, match_type, target_platform, upstream_model, endpoint, priority, enabled, notes)
 SELECT id, $2, $3, $4, $5, $6, $7, $8, $9 FROM live_group RETURNING id`,
		route.GroupID, route.PublicModel, route.MatchType, route.TargetPlatform, route.UpstreamModel,
		route.Endpoint, route.Priority, route.Enabled, route.Notes).Scan(&route.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return service.ErrGroupNotFound
	}
	return compositeRoutePersistenceError(err)
}

func (r *compositeModelRouteRepository) Update(ctx context.Context, route *service.CompositeModelRoute) error {
	result, err := r.db.ExecContext(ctx, `WITH live_group AS (
 SELECT id FROM groups WHERE id=$1 AND deleted_at IS NULL AND platform='composite' FOR SHARE
 ) UPDATE composite_model_routes SET public_model=$3, match_type=$4, target_platform=$5,
 upstream_model=$6, endpoint=$7, priority=$8, enabled=$9, notes=$10, updated_at=NOW()
 WHERE group_id IN (SELECT id FROM live_group) AND id=$2 AND deleted_at IS NULL`,
		route.GroupID, route.ID, route.PublicModel, route.MatchType, route.TargetPlatform,
		route.UpstreamModel, route.Endpoint, route.Priority, route.Enabled, route.Notes)
	if err != nil {
		return compositeRoutePersistenceError(err)
	}
	return requireCompositeRouteAffected(result)
}

func (r *compositeModelRouteRepository) Delete(ctx context.Context, groupID, routeID int64) error {
	result, err := r.db.ExecContext(ctx, `WITH live_group AS (
 SELECT id FROM groups WHERE id=$1 AND deleted_at IS NULL AND platform='composite' FOR SHARE
 ) UPDATE composite_model_routes SET deleted_at=NOW(), updated_at=NOW()
 WHERE group_id IN (SELECT id FROM live_group) AND id=$2 AND deleted_at IS NULL`, groupID, routeID)
	if err != nil {
		return err
	}
	return requireCompositeRouteAffected(result)
}

func requireCompositeRouteAffected(result sql.Result) error {
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count == 0 {
		return service.ErrCompositeRouteNotFound
	}
	return nil
}
