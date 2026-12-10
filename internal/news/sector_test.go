package news

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func sectorEnvelope(total int, rows []map[string]any) map[string]any {
	return map[string]any{"rc": 0, "data": map[string]any{"total": total, "diff": rows}}
}

func sectorBoard(code, name string) map[string]any {
	return map[string]any{"f12": code, "f14": name}
}

func sectorMember(code string, market int, name string) map[string]any {
	return map[string]any{"f12": code, "f13": market, "f14": name}
}

func TestSectorSourceListMergesKindsAndPaginates(t *testing.T) {
	requests := map[string]int{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fs := r.URL.Query().Get("fs")
		page, _ := strconv.Atoi(r.URL.Query().Get("pn"))
		requests[fs]++
		w.Header().Set("Content-Type", "application/json")
		switch fs {
		case "m:90+t:2":
			rows := []map[string]any{}
			if page == 1 {
				for index := 0; index < sectorPageSize; index++ {
					rows = append(rows, sectorBoard(fmt.Sprintf("BK%04d", index+1), fmt.Sprintf("行业%d", index+1)))
				}
				_ = json.NewEncoder(w).Encode(sectorEnvelope(sectorPageSize+1, rows))
				return
			}
			rows = append(rows, sectorBoard("BK0101", "行业101"))
			_ = json.NewEncoder(w).Encode(sectorEnvelope(sectorPageSize+1, rows))
		case "m:90+t:3":
			// BK0001 is deliberately shared with the industry response.
			_ = json.NewEncoder(w).Encode(sectorEnvelope(2, []map[string]any{
				sectorBoard("BK0001", "行业龙头"),
				sectorBoard("BK2001", "概念主题"),
			}))
		default:
			t.Fatalf("unexpected fs=%q", fs)
		}
	}))
	defer server.Close()

	source := NewSectorSource(server.URL, time.Second, 0)
	defer source.Close()
	sectors, err := source.List(context.Background())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(sectors) != sectorPageSize+2 || sectors[0].Code != "BK0001" || sectors[len(sectors)-1].Code != "BK2001" {
		t.Fatalf("sectors = %d %+v", len(sectors), sectors[0])
	}
	if sectors[0].Kind != "industry,concept" {
		t.Fatalf("merged kind = %q", sectors[0].Kind)
	}
	if requests["m:90+t:2"] != 2 || requests["m:90+t:3"] != 1 {
		t.Fatalf("requests = %+v", requests)
	}
}

func TestSectorSourceMembersNormalizesCodesAndPages(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.URL.Query().Get("fs") != "b:BK0001" {
			t.Fatalf("unexpected fs=%q", r.URL.Query().Get("fs"))
		}
		page, _ := strconv.Atoi(r.URL.Query().Get("pn"))
		rows := []map[string]any{}
		if page == 1 {
			rows = append(rows,
				sectorMember("600000", 1, "浦发银行"),
				sectorMember("000001", 0, "平安银行"),
				sectorMember("300750", 0, "宁德时代"),
				sectorMember("830000", 0, "北交所"),
				sectorMember("600001", 0, "市场不匹配"),
				sectorMember("000002", 1, "市场不匹配"),
			)
			// Keep the response below the page size so the total drives pagination.
			_ = json.NewEncoder(w).Encode(sectorEnvelope(sectorPageSize+1, rows))
			return
		}
		rows = append(rows, sectorMember("688981", 1, "中芯国际"))
		_ = json.NewEncoder(w).Encode(sectorEnvelope(sectorPageSize+1, rows))
	}))
	defer server.Close()

	source := NewSectorSource(server.URL, time.Second, 0)
	defer source.Close()
	codes, err := source.Members(context.Background(), Sector{Code: "BK0001"})
	if err != nil {
		t.Fatalf("Members: %v", err)
	}
	want := []string{"sh600000", "sh688981", "sz000001", "sz300750"}
	if len(codes) != len(want) {
		t.Fatalf("codes = %v, want %v", codes, want)
	}
	for index := range want {
		if codes[index] != want[index] {
			t.Fatalf("codes = %v, want %v", codes, want)
		}
	}
	if requests != 2 {
		t.Fatalf("requests = %d, want 2", requests)
	}
}

func TestSectorSourceRejectsInvalidResponsesAndInputs(t *testing.T) {
	cases := []struct {
		name   string
		body   string
		status int
		want   string
	}{
		{name: "zero total", body: `{"rc":0,"data":{"total":0,"diff":[]}}`, status: http.StatusOK, want: "invalid total"},
		{name: "bad envelope", body: `{"rc":1,"data":{"total":1}}`, status: http.StatusOK, want: "invalid envelope"},
		{name: "bad rows", body: `{"rc":0,"data":{"total":1,"diff":{}}}`, status: http.StatusOK, want: "invalid rows"},
		{name: "forbidden", body: `{}`, status: http.StatusForbidden, want: "HTTP 403"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(test.status)
				_, _ = w.Write([]byte(test.body))
			}))
			defer server.Close()
			source := NewSectorSource(server.URL, time.Second, 0)
			defer source.Close()
			if _, err := source.List(context.Background()); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("List error = %v, want %q", err, test.want)
			}
		})
	}

	source := NewSectorSource("://bad", time.Second, 0)
	defer source.Close()
	if _, err := source.List(context.Background()); err == nil || !strings.Contains(err.Error(), "invalid sector endpoint") {
		t.Fatalf("invalid endpoint error = %v", err)
	}
	if _, err := source.Members(context.Background(), Sector{Code: "600000"}); err == nil || !strings.Contains(err.Error(), "invalid sector code") {
		t.Fatalf("invalid member sector error = %v", err)
	}
}
