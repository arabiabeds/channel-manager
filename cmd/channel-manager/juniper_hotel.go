package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/arabiabeds/channel-manager/internal/juniper"
)

const juniperHotelUsage = "usage: channel-manager juniper-hotel <hotel-code> <from> <to>"

// extranetReader is the part of juniper.Extranet juniperHotel needs.
type extranetReader interface {
	HotelList(ctx context.Context, hotelCode int) (juniper.ExtranetHotel, error)
	HotelRates(ctx context.Context, hotelCode, contractCode int, from, to string) (juniper.ContractARI, error)
}

// runJuniperHotel is read-only and needs only the Juniper settings, not the
// rest of the configuration (which wants the database).
func runJuniperHotel() error {
	dm, email, pw := os.Getenv("JUNIPER_DM_URL"), os.Getenv("JUNIPER_EMAIL"), os.Getenv("JUNIPER_PASSWORD")
	if dm == "" || email == "" || pw == "" {
		return errors.New("JUNIPER_DM_URL, JUNIPER_EMAIL and JUNIPER_PASSWORD are required")
	}
	url, err := juniper.ExtranetURL(dm)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	fmt.Println("endpoint:", url)
	return juniperHotel(ctx, os.Args[2:], juniper.NewExtranet(url, email, pw, nil), os.Stdout)
}

func parseDay(s string) (time.Time, bool) {
	t, err := time.Parse("2006-01-02", s)
	return t, err == nil && t.Format("2006-01-02") == s
}

// juniperHotel prints a hotel's contracts and, per contract, allotment, stop
// sales, releases and restrictions of every room type for from..to.
func juniperHotel(ctx context.Context, args []string, ex extranetReader, out io.Writer) error {
	if len(args) != 3 {
		return errors.New(juniperHotelUsage)
	}
	hotel, err := strconv.Atoi(args[0])
	if err != nil || hotel <= 0 {
		return errors.New(juniperHotelUsage)
	}
	from, to := args[1], args[2]
	f, okF := parseDay(from)
	t, okT := parseDay(to)
	if !okF || !okT {
		return fmt.Errorf("dates must be YYYY-MM-DD: %s", juniperHotelUsage)
	}
	if from > to {
		return errors.New("from is after to")
	}
	if t.Sub(f)/(24*time.Hour) >= 366 {
		return errors.New("at most 366 nights")
	}

	h, err := ex.HotelList(ctx, hotel)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "hotel %d %s %s\n", h.Code, h.JPCode, h.Name)
	failed := false
	for _, c := range h.Contracts {
		fmt.Fprintf(out, "\ncontract %d %s\n", c.Code, c.Name)
		fmt.Fprintf(out, "  active=%t writable=%t currency=%s recommended_prices=%t direct_payment=%t season=%s..%s",
			c.Active, c.ModificationsAllowed, c.Currency, c.RecommendedPrices, c.DirectPayment, c.Season.From, c.Season.To)
		if c.AllowModificationsTo != "" {
			fmt.Fprintf(out, " allow_modifications_to=%s", c.AllowModificationsTo)
		}
		fmt.Fprintln(out)
		boards := make([]string, 0, len(c.Boards))
		for _, b := range c.Boards {
			boards = append(boards, fmt.Sprintf("%d %s", b.Code, b.Name))
		}
		if len(boards) == 0 {
			boards = []string{"-"}
		}
		fmt.Fprintf(out, "  boards: %s\n", strings.Join(boards, " | "))
		roomTable(out, c)

		if !c.ModificationsAllowed {
			fmt.Fprintln(out, "  read-only contract: allotment cannot be read")
			continue
		}
		_, okF := parseDay(c.Season.From)
		_, okT := parseDay(c.Season.To)
		if !okF || !okT {
			fmt.Fprintln(out, "  season unknown: nothing read")
			continue
		}
		cf, ct := max(from, c.Season.From), min(to, c.Season.To)
		if cf > ct {
			fmt.Fprintf(out, "  %s..%s is outside the season\n", from, to)
			continue
		}
		ari, err := ex.HotelRates(ctx, h.Code, c.Code, cf, ct)
		if err != nil {
			if ctx.Err() != nil {
				return err
			}
			fmt.Fprintf(out, "  error: %v\n", err)
			failed = true
			continue
		}
		fmt.Fprintln(out)
		nightsTable(out, c, ari, cf, ct)
	}
	if failed {
		return errors.New("some contracts could not be read")
	}
	return nil
}

func newTab(out io.Writer) *tabwriter.Writer { return tabwriter.NewWriter(out, 0, 0, 2, ' ', 0) }

func span(min, max int, unit string) string {
	if min == max {
		return strconv.Itoa(min) + unit
	}
	return fmt.Sprintf("%d-%d%s", min, max, unit)
}

func roomTable(out io.Writer, c juniper.Contract) {
	if len(c.RoomTypes) == 0 {
		return
	}
	w := newTab(out)
	fmt.Fprintln(w, "  ROOM\tPRICED\tMAX PAX\tADDITIONAL FROM\tOCCUPANCIES\tNAME")
	for _, r := range c.RoomTypes {
		priced, add := "per person", "-"
		if r.PriceByRoom {
			priced = "per room"
		}
		if r.AdditionalFrom > 0 {
			add = strconv.Itoa(r.AdditionalFrom)
		}
		occ := make([]string, 0, len(r.Occupancies))
		for _, o := range r.Occupancies {
			occ = append(occ, span(o.MinAdults, o.MaxAdults, "A")+span(o.MinChildren, o.MaxChildren, "C"))
		}
		if len(occ) == 0 {
			occ = []string{"-"}
		}
		fmt.Fprintf(w, "  %d\t%s\t%d\t%s\t%s\t%s\n", r.Code, priced, r.MaxPaxes, add, strings.Join(occ, ", "), r.Name)
	}
	w.Flush()
}

func dash(n int, ok bool) string {
	if !ok {
		return "-"
	}
	return strconv.Itoa(n)
}

func restrictionText(rs []juniper.Restriction) string {
	if len(rs) == 0 {
		return "-"
	}
	parts := make([]string, 0, len(rs))
	for _, r := range rs {
		p := r.Type
		if r.Type == juniper.RestrictionMinimumStay {
			p += " " + strconv.Itoa(r.MinNights)
		}
		if len(r.Boards) > 0 {
			ids := make([]string, 0, len(r.Boards))
			for _, b := range r.Boards {
				ids = append(ids, strconv.Itoa(b))
			}
			p += " boards " + strings.Join(ids, ",")
		}
		if r.WeekDays != "" {
			p += " days " + r.WeekDays
		}
		parts = append(parts, p)
	}
	return strings.Join(parts, "; ")
}

// nightsTable prints one row per room type and stretch of consecutive dates
// with the same cells.
func nightsTable(out io.Writer, c juniper.Contract, ari juniper.ContractARI, from, to string) {
	if len(c.RoomTypes) == 0 {
		return
	}
	w := newTab(out)
	fmt.Fprintln(w, "  ROOM\tFROM\tTO\tAVAIL\tBASE\tUSED\tFREE\tSTOP\tRELEASE\tRESTRICTIONS")
	f, _ := parseDay(from)
	end, _ := parseDay(to)
	for _, r := range c.RoomTypes {
		var rowFrom, rowTo, prev string
		flush := func() {
			if rowFrom != "" {
				fmt.Fprintf(w, "  %d\t%s\t%s\t%s\n", r.Code, rowFrom, rowTo, prev)
			}
		}
		for d := f; !d.After(end); d = d.AddDate(0, 0, 1) {
			date := d.Format("2006-01-02")
			n := ari.Night(r.Code, date)
			free := "-"
			if n.HasAllotment {
				free = "no"
				if n.FreeSales {
					free = "yes"
				}
			}
			stop := n.StopSale
			if stop == "" {
				stop = "-"
			}
			cells := strings.Join([]string{dash(n.Available, n.HasAllotment), dash(n.Base, n.HasAllotment), dash(n.Used, n.HasAllotment),
				free, stop, dash(n.Release, n.Release > 0), restrictionText(n.Restrictions)}, "\t")
			if rowFrom != "" && cells == prev {
				rowTo = date
				continue
			}
			flush()
			rowFrom, rowTo, prev = date, date, cells
		}
		flush()
	}
	w.Flush()
}
