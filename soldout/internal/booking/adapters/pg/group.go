package pg

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/nikolaysavelev/soldout/internal/booking/api"
	"github.com/nikolaysavelev/soldout/internal/platform/db"
)

// LockUser использует один bigint. Два int у LockSeat занимают другое пространство ключей.
func (q *queries) LockUser(ctx context.Context, eventID, userID uuid.UUID) error {
	_, err := q.db.Exec(ctx, `/* booking.lock_user */
        SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, eventID.String()+":"+userID.String())
	if err != nil {
		return fmt.Errorf("booking/pg: блокировка пользователя: %w", err)
	}
	return nil
}

// FindGroup восстанавливает первоначальный результат независимо от текущего статуса hold.
func (q *queries) FindGroup(ctx context.Context, in api.CreateGroupInput) (api.HoldGroup, bool, error) {
	var g api.HoldGroup
	var size int
	err := q.db.QueryRow(ctx, `/* booking.find_group */
        SELECT g.id, g.sector_id, g.size, g.row_no, g.first_no,
               array_agg(h.id ORDER BY h.seat_id), array_agg(h.seat_id ORDER BY h.seat_id),
               min(h.expires_at)
        FROM hold_groups g JOIN holds h ON h.group_id = g.id
        WHERE g.event_id = $1 AND g.user_id = $2 AND g.idempotency_key = $3
        GROUP BY g.id`, in.EventID, in.UserID, in.IdempotencyKey).
		Scan(&g.ID, &g.SectorID, &size, &g.RowNo, &g.FirstNo, &g.HoldIDs, &g.SeatIDs, &g.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return api.HoldGroup{}, false, nil
	}
	if err != nil {
		return api.HoldGroup{}, false, fmt.Errorf("booking/pg: поиск группы: %w", err)
	}
	if g.SectorID != in.SectorID || size != in.Size {
		return api.HoldGroup{}, false, api.ErrIdempotencyConflict
	}
	g.ExpiresAt = g.ExpiresAt.UTC()
	return g, true, nil
}

func (q *queries) TakenSeats(ctx context.Context, eventID uuid.UUID) (map[int64]bool, error) {
	rows, err := q.db.Query(ctx, `/* booking.group_taken */
        SELECT seat_id FROM holds WHERE event_id = $1 AND status IN ('active','confirmed')`, eventID)
	if err != nil {
		return nil, fmt.Errorf("booking/pg: занятые места: %w", err)
	}
	defer rows.Close()
	taken := make(map[int64]bool)
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("booking/pg: чтение места: %w", err)
		}
		taken[id] = true
	}
	return taken, rows.Err()
}

// LockGroupSeats берёт те же ключи, что LockSeat, одним вызовом PostgreSQL.
// Упорядоченный список исключает разный порядок захвата у пересекающихся групп.
func (q *queries) LockGroupSeats(ctx context.Context, eventID uuid.UUID, seatIDs []int64) error {
	_, err := q.db.Exec(ctx, `/* booking.group_lock_seats */
        SELECT pg_advisory_xact_lock(hashtext($1::text), s.id::int)
        FROM unnest($2::bigint[]) AS s(id) ORDER BY s.id`, eventID, seatIDs)
	if err != nil {
		return fmt.Errorf("booking/pg: блокировка мест группы: %w", err)
	}
	return nil
}

func (q *queries) InsertGroup(ctx context.Context, in api.CreateGroupInput, g api.HoldGroup, now time.Time) error {
	_, err := q.db.Exec(ctx, `/* booking.insert_group */
        INSERT INTO hold_groups(id,event_id,user_id,sector_id,size,row_no,first_no,idempotency_key)
        VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
		g.ID, in.EventID, in.UserID, g.SectorID, in.Size, g.RowNo, g.FirstNo, in.IdempotencyKey)
	if err != nil {
		return fmt.Errorf("booking/pg: запись группы: %w", err)
	}
	// unnest соединяет массивы попарно. Уникальный индекс проверяет каждое место.
	tag, err := q.db.Exec(ctx, `/* booking.group_insert_holds */
        INSERT INTO holds(id,event_id,user_id,seat_id,group_id,status,expires_at,created_at)
        SELECT p.hold_id,$3,$4,p.seat_id,$5,'active',$6,$7
        FROM unnest($1::uuid[], $2::bigint[]) AS p(hold_id,seat_id)`,
		g.HoldIDs, g.SeatIDs, in.EventID, in.UserID, g.ID, g.ExpiresAt, now)
	if db.IsUniqueViolation(err, "holds_taken_uidx") || db.IsUniqueViolation(err, "uniq_active_hold") {
		return api.ErrSeatHeld
	}
	if err != nil {
		return fmt.Errorf("booking/pg: запись мест группы: %w", err)
	}
	if tag.RowsAffected() != int64(in.Size) {
		return fmt.Errorf("booking/pg: ожидалось %d мест, записано %d", in.Size, tag.RowsAffected())
	}
	return nil
}
