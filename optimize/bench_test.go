package optimize

import "testing"

func BenchmarkBest(b *testing.B) {
	var assets []Asset
	for i := range 22 {
		assets = append(assets, Asset{ID: string(rune('a' + i)), Kind: "driver", Price: 5 + float64(i%9)*3, Points: float64((i * 7) % 23)})
	}
	for i := range 11 {
		assets = append(assets, Asset{ID: string(rune('A' + i)), Kind: "constructor", Price: 6 + float64(i)*2.5, Points: float64((i * 5) % 17)})
	}
	opt := Options{Budget: 100, DriverSlots: 5, ConstructorSlots: 2, TopN: 5, CurrentTeam: []string{"a", "b", "c", "d", "e", "A", "B"}, FreeTransfers: 2, TransferPenalty: -10}
	for b.Loop() {
		Best(assets, opt)
	}
}
