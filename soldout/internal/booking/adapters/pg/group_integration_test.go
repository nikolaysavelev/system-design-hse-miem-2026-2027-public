package pg_test

import (
	"errors"
	"log/slog"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	bookingpg "github.com/nikolaysavelev/soldout/internal/booking/adapters/pg"
	"github.com/nikolaysavelev/soldout/internal/booking/api"
	"github.com/nikolaysavelev/soldout/internal/booking/app"
)

func TestGroupHold(t *testing.T) {
	ctx, pool := bookingDB(t)
	store := bookingpg.New(pool)
	event := uuid.MustParse("10000000-0000-4000-8000-000000000001")
	sector := uuid.MustParse("30000000-0000-4000-8000-0000000003e9")
	cat := fakeCatalog{eventID: event, venueID: uuid.MustParse("20000000-0000-4000-8000-000000000001")}
	svc := app.New(store, cat, fakeQueue{}, fakePayment{}, fakeTickets{}, app.Options{TicketPriceMinor: 100}, slog.Default())
	request := func() api.CreateGroupInput {
		return api.CreateGroupInput{EventID: event, UserID: uuid.New(), SectorID: sector, AdmissionToken: "ok", Size: 4, IdempotencyKey: uuid.NewString()}
	}
	single := func(user uuid.UUID, seat int64) (api.Hold, error) {
		return svc.CreateHold(ctx, api.CreateHoldInput{EventID: event, UserID: user, SeatID: seat, AdmissionToken: "ok"})
	}
	release := func(ids ...uuid.UUID) {
		t.Helper()
		for _, id := range ids {
			if err := svc.ReleaseHold(ctx, id); err != nil {
				t.Fatal(err)
			}
		}
	}
	checkCount := func(groupCount, active int) {
		t.Helper()
		var g, h int
		if err := pool.QueryRow(ctx, `/* test.group_counts */ SELECT (SELECT count(*) FROM hold_groups),
            (SELECT count(*) FROM holds WHERE status='active')`).Scan(&g, &h); err != nil {
			t.Fatal(err)
		}
		if g != groupCount || h != active {
			t.Fatalf("групп %d, активных мест %d, ожидалось %d и %d", g, h, groupCount, active)
		}
	}

	in := request()
	in.AdmissionToken = ""
	if _, _, err := svc.CreateGroup(ctx, in); !errors.Is(err, api.ErrAdmissionRequired) {
		t.Fatalf("без допуска: %v", err)
	}
	in = request()
	in.Size = 5
	if _, _, err := svc.CreateGroup(ctx, in); !errors.Is(err, api.ErrValidation) {
		t.Fatalf("размер 5: %v", err)
	}

	// Конфликт на последнем месте после записи заголовка. Вся попытка должна откатиться.
	occupied, err := single(uuid.New(), 7)
	if err != nil {
		t.Fatal(err)
	}
	in = request()
	in.Size = 2
	g := api.HoldGroup{ID: uuid.New(), SectorID: sector, RowNo: 1, FirstNo: 6, SeatIDs: []int64{6, 7},
		HoldIDs: []uuid.UUID{uuid.New(), uuid.New()}, ExpiresAt: time.Now().Add(time.Minute)}
	err = store.InTx(ctx, func(tx app.Tx) error { return tx.InsertGroup(ctx, in, g, time.Now()) })
	if !errors.Is(err, api.ErrSeatHeld) {
		t.Fatalf("вместо конфликта места: %v", err)
	}
	if _, _, err := svc.CreateGroup(ctx, request()); !errors.Is(err, api.ErrNoAdjacent) {
		t.Fatalf("нет отрезка: %v", err)
	}
	checkCount(0, 1)
	release(occupied.ID)

	// Группа из четырёх и одиночная бронь другого места претендуют на общий лимит.
	in = request()
	start := make(chan struct{})
	results := make(chan error, 2)
	go func() {
		<-start
		_, err := single(in.UserID, 10)
		results <- err
	}()
	go func() {
		<-start
		_, _, err := svc.CreateGroup(ctx, in)
		results <- err
	}()
	close(start)
	a, b := <-results, <-results
	if a != nil {
		a, b = b, a
	}
	if a != nil || !errors.Is(b, api.ErrHoldLimit) {
		t.Fatalf("гонка за лимит: %v, %v", a, b)
	}
}

func TestGroupReplayAfterSalesClose(t *testing.T) {
	ctx, pool := bookingDB(t)
	cat := &fakeCatalog{
		eventID: uuid.MustParse("10000000-0000-4000-8000-000000000001"),
		venueID: uuid.MustParse("20000000-0000-4000-8000-000000000001"),
	}
	svc := app.New(bookingpg.New(pool), cat, fakeQueue{}, fakePayment{}, fakeTickets{}, app.Options{}, slog.Default())
	in := api.CreateGroupInput{
		EventID: cat.eventID, UserID: uuid.New(), SectorID: uuid.MustParse("30000000-0000-4000-8000-0000000003e9"),
		Size: 2, AdmissionToken: "ok", IdempotencyKey: uuid.NewString(),
	}
	original, created, err := svc.CreateGroup(ctx, in)
	if err != nil || !created {
		t.Fatalf("создание группы: created=%v, err=%v", created, err)
	}

	cat.closed = true
	got, created, err := svc.CreateGroup(ctx, in)
	if err != nil || created || !reflect.DeepEqual(got, original) {
		t.Fatalf("повтор после закрытия продаж: created=%v, err=%v, ответ совпал=%v", created, err, reflect.DeepEqual(got, original))
	}
	invalid := in
	invalid.AdmissionToken = ""
	if _, _, err := svc.CreateGroup(ctx, invalid); !errors.Is(err, api.ErrAdmissionRequired) {
		t.Fatalf("повтор без допуска: %v", err)
	}
	changed := in
	changed.Size++
	if _, _, err := svc.CreateGroup(ctx, changed); !errors.Is(err, api.ErrIdempotencyConflict) {
		t.Fatalf("изменённый размер группы: %v", err)
	}
	in.IdempotencyKey = uuid.NewString()
	if _, _, err := svc.CreateGroup(ctx, in); !errors.Is(err, api.ErrSalesClosed) {
		t.Fatalf("новый ключ после закрытия продаж: %v", err)
	}
	var groups, holds int
	if err := pool.QueryRow(ctx, `/* test.replay_counts */
		SELECT (SELECT count(*) FROM hold_groups), (SELECT count(*) FROM holds)`).Scan(&groups, &holds); err != nil {
		t.Fatal(err)
	}
	if groups != 1 || holds != 2 {
		t.Fatalf("после повторов получено групп %d, удержаний %d, ожидалось 1 и 2", groups, holds)
	}
}

// На чистом мероприятии четыре места, много покупателей и повторы с тем же ключом.
func TestGroupRace(t *testing.T) {
	ctx, pool := bookingDB(t)
	event := uuid.MustParse("10000000-0000-4000-8000-000000000001")
	sector := uuid.MustParse("30000000-0000-4000-8000-0000000003e9")
	cat := fakeCatalog{eventID: event, venueID: uuid.MustParse("20000000-0000-4000-8000-000000000001")}
	svc := app.New(bookingpg.New(pool), cat, fakeQueue{}, fakePayment{}, fakeTickets{}, app.Options{TicketPriceMinor: 100}, slog.Default())
	type result struct {
		in      api.CreateGroupInput
		group   api.HoldGroup
		created bool
		err     error
	}
	const buyers = 10
	results := make(chan result, 2*buyers)
	start := make(chan struct{})
	for i := 0; i < buyers; i++ {
		in := api.CreateGroupInput{EventID: event, UserID: uuid.New(), SectorID: sector, AdmissionToken: "ok", Size: 4, IdempotencyKey: uuid.NewString()}
		for j := 0; j < 2; j++ {
			go func() {
				<-start
				g, created, err := svc.CreateGroup(ctx, in)
				results <- result{in, g, created, err}
			}()
		}
	}
	close(start)
	var winner, repeat result
	var created, replayed int
	for i := 0; i < 2*buyers; i++ {
		r := <-results
		switch {
		case errors.Is(r.err, api.ErrNoAdjacent):
			continue
		case r.err != nil:
			t.Errorf("неожиданная ошибка: %v", r.err)
		case r.created:
			created++
			winner = r
		default:
			replayed++
			repeat = r
		}
	}
	if created != 1 || replayed != 1 || !reflect.DeepEqual(winner.group, repeat.group) || len(winner.group.HoldIDs) != 4 {
		t.Fatalf("создано %d, повторов %d, результаты %+v и %+v", created, replayed, winner.group, repeat.group)
	}
	var n int
	if err := pool.QueryRow(ctx, "/* test.groups */ SELECT count(*) FROM hold_groups").Scan(&n); err != nil || n != 1 {
		t.Fatalf("групп %d: %v", n, err)
	}
	other := winner.in
	other.Size = 2
	if _, _, err := svc.CreateGroup(ctx, other); !errors.Is(err, api.ErrIdempotencyConflict) {
		t.Fatalf("повтор с другим размером: %v", err)
	}
	order, _, err := svc.CreateOrder(ctx, api.CreateOrderInput{HoldIDs: winner.group.HoldIDs, UserID: winner.in.UserID, IdempotencyKey: uuid.NewString()})
	if err != nil || order.AmountMinor != 400 {
		t.Fatalf("заказ %+v: %v", order, err)
	}
	paid, err := svc.PayOrder(ctx, api.PayOrderInput{OrderID: order.ID})
	if err != nil || paid.Status != api.OrderPaid {
		t.Fatalf("оплата %+v: %v", paid, err)
	}
	if got, created, err := svc.CreateGroup(ctx, winner.in); err != nil || created || !reflect.DeepEqual(got, winner.group) {
		t.Fatalf("повтор после оплаты: %+v %v", got, err)
	}
}
