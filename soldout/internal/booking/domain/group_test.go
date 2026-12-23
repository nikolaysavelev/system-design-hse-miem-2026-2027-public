package domain

import (
	"slices"
	"testing"

	catalog "github.com/nikolaysavelev/soldout/internal/catalog/api"
)

func TestAdjacent(t *testing.T) {
	seats := []catalog.Seat{
		{ID: 1, RowNo: 0, SeatNo: 1},
		{ID: 80, RowNo: 1, SeatNo: 1}, {ID: 10, RowNo: 1, SeatNo: 2},
		{ID: 11, RowNo: 1, SeatNo: 4}, {ID: 12, RowNo: 2, SeatNo: 5},
		{ID: 16, RowNo: 2, SeatNo: 6}, {ID: 14, RowNo: 2, SeatNo: 7}, {ID: 15, RowNo: 2, SeatNo: 8},
	}
	for _, tc := range []struct {
		name  string
		n     int
		taken map[int64]bool
		want  []int64
	}{
		{"один", 1, nil, []int64{80}},
		{"ID не по порядку", 2, nil, []int64{80, 10}},
		{"пропущен номер и сменился ряд", 3, nil, []int64{12, 16, 14}},
		{"четыре в конце", 4, nil, []int64{12, 16, 14, 15}},
		{"занято посередине", 3, map[int64]bool{16: true}, nil},
		{"занято первое место второго ряда", 3, map[int64]bool{12: true}, []int64{16, 14, 15}},
		{"первый подходящий ряд", 2, map[int64]bool{80: true, 16: true}, []int64{14, 15}},
		{"ноль", 0, nil, nil}, {"превышение лимита", 5, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got []int64
			for _, s := range Adjacent(seats, tc.taken, tc.n) {
				got = append(got, s.ID)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("места %v, нужны %v", got, tc.want)
			}
		})
	}
}
