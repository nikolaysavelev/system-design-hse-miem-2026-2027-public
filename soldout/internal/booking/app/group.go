package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/nikolaysavelev/soldout/internal/booking/api"
	"github.com/nikolaysavelev/soldout/internal/booking/domain"
	catalog "github.com/nikolaysavelev/soldout/internal/catalog/api"
	"github.com/nikolaysavelev/soldout/internal/platform/otel"
	queue "github.com/nikolaysavelev/soldout/internal/queue/api"
)

// CreateGroup повторяет всю транзакцию после конфликта за место, но не при ошибке commit.
func (s *Service) CreateGroup(ctx context.Context, in api.CreateGroupInput) (group api.HoldGroup, created bool, err error) {
	ctx, span := otel.Start(ctx, "booking.CreateGroup", otel.Int("group.size", in.Size))
	defer otel.End(span, &err)
	if in.EventID == uuid.Nil || in.UserID == uuid.Nil || in.SectorID == uuid.Nil ||
		in.Size < 1 || in.Size > api.MaxTicketsPerUser || strings.TrimSpace(in.IdempotencyKey) == "" || len(in.IdempotencyKey) > 128 {
		return group, false, fmt.Errorf("%w: нужны event_id, sector_id, user_id, size от 1 до 4 и ключ до 128 байт", api.ErrValidation)
	}
	if err := s.queue.Validate(ctx, in.AdmissionToken, in.EventID, in.UserID); err != nil {
		if errors.Is(err, queue.ErrAdmissionInvalid) {
			return group, false, api.ErrAdmissionRequired
		}
		return group, false, err
	}
	ev, err := s.catalog.GetEvent(ctx, in.EventID)
	if err != nil {
		return group, false, err
	}
	layout, err := s.catalog.SectorLayout(ctx, in.SectorID)
	if err != nil {
		return group, false, err
	}
	if layout.VenueID != ev.VenueID || layout.Kind != catalog.SectorSeated {
		return group, false, fmt.Errorf("%w: требуется нумерованный сектор этого мероприятия", api.ErrValidation)
	}
	for attempt := 1; attempt <= 3; attempt++ {
		otel.SetAttributes(ctx, otel.Int("group.attempt", attempt))
		err = s.store.InTx(ctx, func(tx Tx) error {
			var e error
			group, created, e = s.reserveGroup(ctx, tx, in, layout, ev.SalesState)
			return e
		})
		if errors.Is(err, api.ErrSeatHeld) {
			continue
		}
		if err != nil {
			return api.HoldGroup{}, false, err
		}
		if created {
			for i, seatID := range group.SeatIDs {
				s.publishSeat(ctx, in.EventID, seatID, api.SeatStateHeld, group.HoldIDs[i])
			}
		}
		return group, created, nil
	}
	return api.HoldGroup{}, false, api.ErrGroupBusy
}

func (s *Service) reserveGroup(ctx context.Context, tx Tx, in api.CreateGroupInput, layout catalog.Layout, sales catalog.SalesState) (api.HoldGroup, bool, error) {
	if err := tx.LockUser(ctx, in.EventID, in.UserID); err != nil {
		return api.HoldGroup{}, false, err
	}
	group, found, err := tx.FindGroup(ctx, in)
	if err != nil || found {
		return group, false, err
	}
	// После закрытия продаж можно только получить результат прошлой попытки.
	if sales != catalog.SalesOpen {
		return group, false, api.ErrSalesClosed
	}
	count, err := tx.CountUserHolds(ctx, in.EventID, in.UserID)
	if err != nil {
		return group, false, err
	}
	if count+in.Size > api.MaxTicketsPerUser {
		return group, false, api.ErrHoldLimit
	}
	taken, err := tx.TakenSeats(ctx, in.EventID)
	if err != nil {
		return group, false, err
	}
	seats := domain.Adjacent(layout.Seats, taken, in.Size)
	if len(seats) == 0 {
		return group, false, api.ErrNoAdjacent
	}

	group = api.HoldGroup{ID: uuid.New(), SectorID: in.SectorID, RowNo: seats[0].RowNo, FirstNo: seats[0].SeatNo}
	for _, seat := range seats {
		group.SeatIDs = append(group.SeatIDs, seat.ID)
		group.HoldIDs = append(group.HoldIDs, uuid.New())
	}
	// Один порядок для всех транзакций исключает цикл ожидания блокировок.
	slices.Sort(group.SeatIDs)
	if err := tx.LockGroupSeats(ctx, in.EventID, group.SeatIDs); err != nil {
		return api.HoldGroup{}, false, err
	}
	now := s.now().UTC().Truncate(time.Microsecond)
	group.ExpiresAt = now.Add(s.opts.HoldTTL)
	if err := tx.InsertGroup(ctx, in, group, now); err != nil {
		return api.HoldGroup{}, false, err
	}
	return group, true, nil
}
