package domain

import (
	"github.com/nikolaysavelev/soldout/internal/booking/api"
	catalog "github.com/nikolaysavelev/soldout/internal/catalog/api"
)

// Adjacent ищет первый свободный отрезок в отсортированной схеме одного сектора.
// Порядок физических мест определяется номерами в ряду, а не первичными ключами БД.
func Adjacent(seats []catalog.Seat, taken map[int64]bool, size int) []catalog.Seat {
	if size < 1 || size > api.MaxTicketsPerUser {
		return nil
	}
	n := 0
	for i, s := range seats {
		if taken[s.ID] || s.RowNo <= 0 || s.SeatNo <= 0 {
			n = 0
			continue
		}
		if n > 0 {
			prev := seats[i-1]
			if prev.RowNo != s.RowNo || prev.SeatNo+1 != s.SeatNo || prev.SectorID != s.SectorID {
				n = 0
			}
		}
		n++
		if n == size {
			return seats[i+1-size : i+1]
		}
	}
	return nil
}
