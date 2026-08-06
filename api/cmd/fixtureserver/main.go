// Command fixtureserver serves deterministic synthetic FHIR R4 data over the
// same search API the real client talks to.
//
// Why this exists: the public HAPI test server is shared, rate-limited, and its
// contents change under you, which makes it a poor thing to demo or test
// against. This generates a stable, obviously-fake HCBS dataset — personal
// care, homemaker and respite visits, their claims, and a realistic spread of
// denial reasons — and serves it with paging and next links so the ingest path
// gets exercised exactly as it would against a real server.
//
// Everything it emits is generated from a fixed seed. There is no real patient
// data here, and there is no code path by which any could appear.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"math/rand"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

func main() {
	addr := flag.String("addr", ":8081", "address to listen on")
	patients := flag.Int("patients", 40, "number of synthetic patients to generate")
	seed := flag.Int64("seed", 20260806, "PRNG seed; the same seed always yields the same dataset")
	flag.Parse()

	data := generate(*patients, *seed)
	log.Printf("fixtureserver: generated %d patients, %d visits, %d claims, %d responses",
		len(data.patients), len(data.encounters)+len(data.appointments), len(data.claims), len(data.responses))

	mux := http.NewServeMux()
	mux.HandleFunc("/baseR4/metadata", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"resourceType": "CapabilityStatement", "fhirVersion": "4.0.1"})
	})
	mux.HandleFunc("/baseR4/{resourceType}", func(w http.ResponseWriter, r *http.Request) {
		data.serveSearch(w, r, r.PathValue("resourceType"))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"resourceType":"OperationOutcome"}`, http.StatusNotFound)
	})

	srv := &http.Server{Addr: *addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	log.Printf("fixtureserver: listening on %s (FHIR base http://localhost%s/baseR4)", *addr, *addr)
	log.Fatal(srv.ListenAndServe())
}

type dataset struct {
	patients      []map[string]any
	practitioners []map[string]any
	organizations []map[string]any
	coverages     []map[string]any
	encounters    []map[string]any
	appointments  []map[string]any
	claims        []map[string]any
	responses     []map[string]any
}

func (d *dataset) byType(rt string) []map[string]any {
	switch rt {
	case "Patient":
		return d.patients
	case "Practitioner":
		return d.practitioners
	case "Organization":
		return d.organizations
	case "Coverage":
		return d.coverages
	case "Encounter":
		return d.encounters
	case "Appointment":
		return d.appointments
	case "Claim":
		return d.claims
	case "ClaimResponse":
		return d.responses
	default:
		return nil
	}
}

func (d *dataset) serveSearch(w http.ResponseWriter, r *http.Request, resourceType string) {
	all := d.byType(resourceType)
	if all == nil {
		writeJSON(w, map[string]any{"resourceType": "Bundle", "type": "searchset", "total": 0, "entry": []any{}})
		return
	}

	q := r.URL.Query()
	count := clamp(atoi(q.Get("_count"), 50), 1, 200)
	offset := clamp(atoi(q.Get("_offset"), 0), 0, len(all))

	end := offset + count
	if end > len(all) {
		end = len(all)
	}
	page := all[offset:end]

	entries := make([]map[string]any, 0, len(page))
	for _, res := range page {
		entries = append(entries, map[string]any{
			"fullUrl":  fmt.Sprintf("http://%s/baseR4/%s/%v", r.Host, resourceType, res["id"]),
			"resource": res,
		})
	}

	links := []map[string]any{{"relation": "self", "url": r.URL.String()}}
	if end < len(all) {
		next := url.Values{}
		next.Set("_count", strconv.Itoa(count))
		next.Set("_offset", strconv.Itoa(end))
		links = append(links, map[string]any{
			"relation": "next",
			"url":      fmt.Sprintf("http://%s/baseR4/%s?%s", r.Host, resourceType, next.Encode()),
		})
	}

	writeJSON(w, map[string]any{
		"resourceType": "Bundle", "type": "searchset",
		"total": len(all), "link": links, "entry": entries,
	})
}

func generate(numPatients int, seed int64) *dataset {
	rng := rand.New(rand.NewSource(seed))
	d := &dataset{}

	given := []string{"Maria", "Jordan", "Ada", "Luis", "Nia", "Omar", "Priya", "Sam", "Tess", "Wes",
		"Ivy", "Kofi", "Lena", "Mateo", "Rosa", "Yuki", "Dev", "Ana", "Ben", "Cleo"}
	family := []string{"Alvarez", "Vega", "Okafor", "Nguyen", "Bell", "Haddad", "Patel", "Ross", "Lund",
		"Ito", "Cruz", "Mbeki", "Novak", "Reyes", "Silva", "Tran", "Ward", "Zhou", "Kaur", "Moss"}

	payers := []struct{ id, name string }{
		{"org-northstar", "North Star Health Plan"},
		{"org-lakeside", "Lakeside MCO"},
		{"org-state-medicaid", "State Medicaid Fee-for-Service"},
	}
	for _, p := range payers {
		d.organizations = append(d.organizations, map[string]any{
			"resourceType": "Organization", "id": p.id, "name": p.name,
			"type": []any{map[string]any{"coding": []any{map[string]any{
				"system": "http://terminology.hl7.org/CodeSystem/organization-type",
				"code":   "pay", "display": "Payer"}}}},
		})
	}

	// Caregivers.
	for i := 0; i < 8; i++ {
		id := fmt.Sprintf("prac-%03d", i+1)
		d.practitioners = append(d.practitioners, map[string]any{
			"resourceType": "Practitioner", "id": id,
			"identifier": []any{map[string]any{
				"system": "http://hl7.org/fhir/sid/us-npi",
				"type":   map[string]any{"coding": []any{map[string]any{"code": "NPI"}}},
				"value":  fmt.Sprintf("1%09d", rng.Intn(1_000_000_000))}},
			"name": []any{map[string]any{"use": "official",
				"family": family[rng.Intn(len(family))], "given": []any{given[rng.Intn(len(given))]}}},
		})
	}

	services := []struct{ code, display string }{
		{"T1019", "Personal care services, per 15 minutes"},
		{"S5130", "Homemaker service, NOS, per 15 minutes"},
		{"S5150", "Unskilled respite care, not hospice, per 15 minutes"},
		{"T1005", "Respite care services, up to 15 minutes"},
	}

	// A denial profile spread that looks like a real agency's aging report:
	// most claims pay, and the failures cluster in visit data and authorization.
	type profile struct {
		weight  int
		outcome string
		carc    []string
		paidPct float64
	}
	profiles := []profile{
		{weight: 55, outcome: "complete", paidPct: 1.0},
		{weight: 12, outcome: "error", carc: []string{"16"}, paidPct: 0},
		{weight: 8, outcome: "error", carc: []string{"197"}, paidPct: 0},
		{weight: 5, outcome: "error", carc: []string{"16", "197"}, paidPct: 0},
		{weight: 5, outcome: "partial", carc: []string{"45"}, paidPct: 0.82},
		{weight: 4, outcome: "error", carc: []string{"27"}, paidPct: 0},
		{weight: 3, outcome: "error", carc: []string{"18"}, paidPct: 0},
		{weight: 3, outcome: "partial", carc: []string{"1"}, paidPct: 0.9},
		{weight: 2, outcome: "error", carc: []string{"29"}, paidPct: 0},
		{weight: 2, outcome: "error", carc: []string{"B7"}, paidPct: 0},
		{weight: 1, outcome: "error", carc: []string{"ZZ42"}, paidPct: 0}, // uncatalogued on purpose
	}
	var weighted []profile
	for _, p := range profiles {
		for i := 0; i < p.weight; i++ {
			weighted = append(weighted, p)
		}
	}

	base := time.Date(2026, 3, 2, 0, 0, 0, 0, time.UTC)
	claimSeq, respSeq, visitSeq := 0, 0, 0

	for i := 0; i < numPatients; i++ {
		pid := fmt.Sprintf("pat-%03d", i+1)
		d.patients = append(d.patients, map[string]any{
			"resourceType": "Patient", "id": pid,
			"identifier": []any{map[string]any{
				"type":  map[string]any{"coding": []any{map[string]any{"code": "MR"}}},
				"value": fmt.Sprintf("MRN-%05d", 10000+i)}},
			"name": []any{map[string]any{"use": "official",
				"family": family[i%len(family)], "given": []any{given[(i*7)%len(given)]}}},
			"gender":    []string{"female", "male", "other"}[rng.Intn(3)],
			"birthDate": time.Date(1935+rng.Intn(50), time.Month(1+rng.Intn(12)), 1+rng.Intn(28), 0, 0, 0, 0, time.UTC).Format("2006-01-02"),
		})

		payer := payers[i%len(payers)]
		covID := fmt.Sprintf("cov-%03d", i+1)
		d.coverages = append(d.coverages, map[string]any{
			"resourceType": "Coverage", "id": covID, "status": "active",
			"subscriberId": fmt.Sprintf("SUB-%06d", 100000+i),
			"beneficiary":  map[string]any{"reference": "Patient/" + pid},
			"payor":        []any{map[string]any{"reference": "Organization/" + payer.id}},
			"period":       map[string]any{"start": "2026-01-01", "end": "2026-12-31"},
		})

		// Three to six visits per patient across March 2026.
		for v := 0; v < 3+rng.Intn(4); v++ {
			visitSeq++
			svc := services[rng.Intn(len(services))]
			prac := d.practitioners[rng.Intn(len(d.practitioners))]["id"]
			day := base.AddDate(0, 0, rng.Intn(28))
			start := day.Add(time.Duration(7+rng.Intn(10)) * time.Hour)
			dur := time.Duration(30+15*rng.Intn(8)) * time.Minute

			// One visit in eight never gets a clock-out: this is the population
			// the "missing verified times" tile is meant to surface.
			missingTimes := rng.Intn(8) == 0
			scheduledOnly := rng.Intn(6) == 0

			if scheduledOnly {
				aid := fmt.Sprintf("appt-%04d", visitSeq)
				d.appointments = append(d.appointments, map[string]any{
					"resourceType": "Appointment", "id": aid, "status": "booked",
					"serviceType": []any{map[string]any{"coding": []any{map[string]any{
						"system": "http://www.ama-assn.org/go/cpt", "code": svc.code, "display": svc.display}}}},
					"start": start.Format(time.RFC3339), "end": start.Add(dur).Format(time.RFC3339),
					"minutesDuration": int(dur.Minutes()),
					"participant": []any{
						map[string]any{"actor": map[string]any{"reference": "Patient/" + pid}, "status": "accepted"},
						map[string]any{"actor": map[string]any{"reference": "Practitioner/" + fmt.Sprint(prac)}, "status": "accepted"},
					},
				})
				continue
			}

			eid := fmt.Sprintf("enc-%04d", visitSeq)
			period := map[string]any{"start": start.Format(time.RFC3339)}
			if !missingTimes {
				period["end"] = start.Add(dur).Format(time.RFC3339)
			}
			d.encounters = append(d.encounters, map[string]any{
				"resourceType": "Encounter", "id": eid, "status": "finished",
				"serviceType": map[string]any{"coding": []any{map[string]any{
					"system": "http://www.ama-assn.org/go/cpt", "code": svc.code, "display": svc.display}}},
				"subject": map[string]any{"reference": "Patient/" + pid},
				"period":  period,
				"participant": []any{map[string]any{
					"individual": map[string]any{"reference": "Practitioner/" + fmt.Sprint(prac)}}},
			})

			// Each delivered visit produces one claim.
			claimSeq++
			clID := fmt.Sprintf("claim-%04d", claimSeq)
			units := int(dur.Minutes() / 15)
			if units < 1 {
				units = 1
			}
			amount := float64(units) * (22.0 + float64(rng.Intn(900))/100.0)
			amount = float64(int(amount*100)) / 100

			d.claims = append(d.claims, map[string]any{
				"resourceType": "Claim", "id": clID, "status": "active", "use": "claim",
				"type":           map[string]any{"coding": []any{map[string]any{"code": "professional"}}},
				"patient":        map[string]any{"reference": "Patient/" + pid},
				"created":        start.Add(48 * time.Hour).Format(time.RFC3339),
				"billablePeriod": map[string]any{"start": start.Format(time.RFC3339), "end": start.Add(dur).Format(time.RFC3339)},
				"insurance": []any{map[string]any{
					"sequence": 1, "focal": true,
					"coverage": map[string]any{"reference": "Coverage/" + covID}}},
				"item": []any{map[string]any{
					"sequence":         1,
					"productOrService": map[string]any{"coding": []any{map[string]any{"code": svc.code, "display": svc.display}}},
					"encounter":        []any{map[string]any{"reference": "Encounter/" + eid}},
					"servicedDate":     start.Format("2006-01-02"),
					"net":              map[string]any{"value": amount, "currency": "USD"}}},
				"total": map[string]any{"value": amount, "currency": "USD"},
			})

			// A visit with no clock-out is much more likely to be denied for
			// missing information — the correlation the dashboard is meant to
			// make visible.
			p := weighted[rng.Intn(len(weighted))]
			if missingTimes && p.outcome == "complete" && rng.Intn(3) > 0 {
				p = profile{outcome: "error", carc: []string{"16"}, paidPct: 0}
			}

			respSeq++
			paid := float64(int(amount*p.paidPct*100)) / 100
			adjudications := []any{map[string]any{
				"category": map[string]any{"coding": []any{map[string]any{"code": "benefit"}}},
				"amount":   map[string]any{"value": paid, "currency": "USD"}}}
			var errs []any
			remaining := amount - paid
			for i, code := range p.carc {
				share := remaining / float64(len(p.carc))
				if i == len(p.carc)-1 {
					share = remaining - share*float64(len(p.carc)-1)
				}
				share = float64(int(share*100)) / 100
				adjudications = append(adjudications, map[string]any{
					"category": map[string]any{"coding": []any{map[string]any{"code": "denied"}}},
					"reason":   map[string]any{"coding": []any{map[string]any{"code": code}}},
					"amount":   map[string]any{"value": share, "currency": "USD"}})
				errs = append(errs, map[string]any{
					"code": map[string]any{"coding": []any{map[string]any{
						"system": "https://x12.org/codes/claim-adjustment-reason-codes", "code": code}}}})
			}

			resp := map[string]any{
				"resourceType": "ClaimResponse", "id": fmt.Sprintf("cresp-%04d", respSeq),
				"status": "active", "outcome": p.outcome,
				"request": map[string]any{"reference": "Claim/" + clID},
				"patient": map[string]any{"reference": "Patient/" + pid},
				"created": start.Add(21 * 24 * time.Hour).Format(time.RFC3339),
				"item":    []any{map[string]any{"itemSequence": 1, "adjudication": adjudications}},
				"payment": map[string]any{
					"amount": map[string]any{"value": paid, "currency": "USD"},
					"date":   start.Add(21 * 24 * time.Hour).Format("2006-01-02")},
			}
			if len(errs) > 0 {
				resp["error"] = errs
				resp["disposition"] = "Denied: " + strings.Join(p.carc, ", ")
			} else {
				resp["disposition"] = "Adjudicated and paid in full"
			}
			d.responses = append(d.responses, resp)
		}
	}
	return d
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/fhir+json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("fixtureserver: encode: %v", err)
	}
}

func atoi(s string, def int) int {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return def
	}
	return n
}

func clamp(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
