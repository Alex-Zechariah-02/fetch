// The Inventory API: merchants, items, stock and the routing of its requests.

package services

import (
	"net/http"
	"slices"
	"strings"
)

type inventory struct {
	merchants []Merchant
	items     []stockItem
	// haystacks are each item's searchable text, lowercased once at reset:
	// names and descriptions never change.
	haystacks    []string
	reservations map[string]reservation
	owner        string // reconciliation owner, unchanged by reset
	held         int
	limit        int
	measure      bool
	recent       arrivals // completed reservation identities, oldest first
}

func (d *inventory) reset() {
	d.merchants = seedMerchants()
	d.items = seedItems()
	d.haystacks = make([]string, len(d.items))
	for i, stock := range d.items {
		merchant, _ := d.merchant(stock.Item.Merchant)
		d.haystacks[i] = strings.ToLower(stock.Item.Name + " " + stock.Item.Description + " " + merchant.Name)
	}
	d.reservations = map[string]reservation{}
	d.held = 0
	d.limit = maxHeld
	// Held reservations stay out of recent, which remembers completed
	// identities for at least one minute in every mode.
	d.recent = measured(d.measure, 0)
	d.recent.life = releaseWindow
}
func (d *inventory) snapshot() any {
	return struct {
		Merchants []Merchant  `json:"merchants"`
		Items     []stockItem `json:"items"`
	}{d.merchants, d.items}
}
func (d *inventory) merchant(id string) (Merchant, bool) {
	for _, merchant := range d.merchants {
		if merchant.ID == id {
			return merchant, true
		}
	}
	return Merchant{}, false
}
func (d *inventory) item(id string) *stockItem {
	for i := range d.items {
		if d.items[i].Item.ID == id {
			return &d.items[i]
		}
	}
	return nil
}

// Inventory domain bounds enforced on stock states, search terms and updates.
const (
	lowStock = 15
	minQuery = 2
	maxQuery = 40
	minPrice = 50
	maxPrice = 100_000
	maxDelta = 100
)

func publicItem(stock stockItem) Item {
	item := stock.Item
	switch {
	case stock.Stock == nil:
		item.StockState = "made_to_order"
	case *stock.Stock-stock.Reserved <= 0:
		item.StockState = "out"
	// Fifteen or fewer free units show as low, so the menu warns before an item runs out.
	case *stock.Stock-stock.Reserved <= lowStock:
		item.StockState = "low"
	default:
		item.StockState = "in_stock"
	}
	return item
}
func ownsMerchant(r *http.Request, merchant string) bool {
	user, found := userByID(r.Header.Get("X-Gateway-Subject"))
	return found && hasRole(r, "MERCHANT") && user.Merchant != nil && *user.Merchant == merchant
}

func (d *inventory) handle(r *http.Request, body []byte) result {
	path := r.URL.Path
	if path == "/internal/reservations/reconcile" && r.Method == http.MethodPost {
		return d.reconcile(body)
	}
	if path == "/internal/reservations" && r.Method == http.MethodPost {
		return d.reserve(r, body)
	}
	if id, ok := oneID(path, "/internal/merchants/"); ok && r.Method == http.MethodGet {
		merchant, found := d.merchant(id)
		if !found {
			return notFound()
		}
		return result{status: http.StatusOK, body: map[string]any{"merchant": merchant}}
	}
	if id, ok := oneID(path, "/internal/reservations/"); ok && r.Method == http.MethodDelete {
		return d.release(id)
	}
	if id, ok := oneID(strings.TrimSuffix(path, "/commit"), "/internal/reservations/"); ok && strings.HasSuffix(path, "/commit") && r.Method == http.MethodPost {
		return d.commit(id)
	}
	if r.Method == http.MethodGet && path == "/inventory/categories" {
		if _, ok := query(r); !ok {
			return invalidQuery()
		}
		return result{status: http.StatusOK, body: map[string]any{"items": seedCategories()}}
	}
	if r.Method == http.MethodGet && path == "/inventory/merchants" {
		q, ok := query(r, "section", "category", "limit", "after")
		if !ok {
			return invalidQuery()
		}
		n, after, ok := pagination(q, defaultPage)
		if !ok || !validSection(q.Get("section")) {
			return invalidQuery()
		}
		if category := q.Get("category"); category != "" && !slices.ContainsFunc(seedCategories(), func(c Category) bool { return c.ID == category }) {
			return invalidQuery()
		}
		if after != "" {
			if _, found := d.merchant(after); !found {
				return invalidQuery()
			}
		}
		items := []Merchant{}
		for _, merchant := range d.merchants {
			if merchant.ID > after && (q.Get("section") == "" || merchant.Section == q.Get("section")) && (q.Get("category") == "" || merchant.Category == q.Get("category")) {
				items = append(items, merchant)
			}
		}
		response := map[string]any{"items": items[:min(n, len(items))]}
		if len(items) > n {
			response["next"] = items[n-1].ID
		}
		return result{status: http.StatusOK, body: response}
	}
	if r.Method == http.MethodGet && path == "/inventory/search" {
		q, ok := query(r, "q", "section")
		// Two characters at least, so a one-letter search cannot run; 40 bounds the term.
		if !ok || !length(q.Get("q"), minQuery, maxQuery) || !validSection(q.Get("section")) {
			return invalidQuery()
		}
		// A hit encodes as {"item", "merchant"}, the order a map gave.
		type hit struct {
			Item     Item     `json:"item"`
			Merchant Merchant `json:"merchant"`
		}
		items := []hit{}
		search := strings.ToLower(q.Get("q"))
		for i, stock := range d.items {
			if !strings.Contains(d.haystacks[i], search) {
				continue
			}
			merchant, _ := d.merchant(stock.Item.Merchant)
			if q.Get("section") == "" || merchant.Section == q.Get("section") {
				items = append(items, hit{publicItem(stock), merchant})
			}
		}
		return result{status: http.StatusOK, body: map[string]any{"items": items}}
	}
	if id, ok := oneID(path, "/inventory/merchants/"); ok && r.Method == http.MethodGet {
		if _, ok := query(r); !ok {
			return invalidQuery()
		}
		merchant, found := d.merchant(id)
		if !found {
			return notFound()
		}
		type group struct {
			Group string `json:"group"`
			Items []Item `json:"items"`
		}
		menu := []group{}
		for _, stock := range d.items {
			if stock.Item.Merchant != id {
				continue
			}
			index := slices.IndexFunc(menu, func(g group) bool { return g.Group == stock.Item.Group })
			if index < 0 {
				menu = append(menu, group{stock.Item.Group, []Item{}})
				index = len(menu) - 1
			}
			menu[index].Items = append(menu[index].Items, publicItem(stock))
		}
		return result{status: http.StatusOK, body: map[string]any{"merchant": merchant, "menu": menu}}
	}
	if id, ok := oneID(path, "/inventory/items/"); ok {
		stock := d.item(id)
		if stock == nil {
			return notFound()
		}
		switch r.Method {
		case http.MethodGet:
			if _, ok := query(r); !ok {
				return invalidQuery()
			}
			merchant, _ := d.merchant(stock.Item.Merchant)
			return result{status: http.StatusOK, body: map[string]any{"item": publicItem(*stock), "merchant": merchant}}
		case http.MethodPatch:
			if !ownsMerchant(r, stock.Item.Merchant) {
				return notFound()
			}
			var change struct {
				Price     *int64 `json:"price_sen"`
				Available *bool  `json:"available"`
			}
			if rejected := decodeBody(r, body, itemBody, &change); rejected != nil {
				return *rejected
			}
			// Order totals multiply this price, so it stays between 50 and 100000 sen.
			if change.Price == nil && change.Available == nil || change.Price != nil && (*change.Price < minPrice || *change.Price > maxPrice) {
				return failure(http.StatusUnprocessableEntity, "invalid_change", "Choose a price or availability change within the allowed range.", "")
			}
			if change.Price != nil {
				stock.Item.Price = *change.Price
			}
			if change.Available != nil {
				stock.Item.Available = *change.Available
			}
			return result{status: http.StatusOK, body: map[string]any{"item": publicItem(*stock)}, effect: "updated " + id}
		}
	}
	if id, ok := oneID(path, "/inventory/stock/"); ok && (r.Method == http.MethodGet || r.Method == http.MethodPatch) {
		stock := d.item(id)
		if stock == nil || r.Header.Get("X-Gateway-Subject") == "" {
			return notFound()
		}
		// Authorization is the gateway's decision, including temporary grants.
		// Only merchant ownership belongs here; Operations can see all stores.
		if hasRole(r, "MERCHANT") && !hasRole(r, "OPERATIONS") && !ownsMerchant(r, stock.Item.Merchant) {
			return notFound()
		}
		if stock.Stock == nil {
			return failure(http.StatusUnprocessableEntity, "invalid_change", "This item is made to order and has no stock count.", "item")
		}
		if r.Method == http.MethodPatch {
			var change struct {
				Delta *int `json:"delta"`
			}
			if rejected := decodeBody(r, body, stockBody, &change); rejected != nil {
				return *rejected
			}
			// One call moves stock by at most 100 units, and a zero change is refused.
			if change.Delta == nil || *change.Delta == 0 || *change.Delta < -maxDelta || *change.Delta > maxDelta {
				return failure(http.StatusUnprocessableEntity, "invalid_change", "Choose a stock change from -100 to 100, excluding zero.", "delta")
			}
			if *stock.Stock+*change.Delta < stock.Reserved {
				return failure(http.StatusConflict, "insufficient_stock", "That change would remove stock reserved for orders.", "delta")
			}
			*stock.Stock += *change.Delta
		} else if _, ok := query(r); !ok {
			return invalidQuery()
		}
		return result{status: http.StatusOK, body: map[string]any{"item": id, "stock": *stock.Stock, "reserved": stock.Reserved}}
	}
	return notFound()
}

func validSection(section string) bool {
	return section == "" || section == "food" || section == "mart"
}
func oneID(path, prefix string) (string, bool) {
	id, ok := strings.CutPrefix(path, prefix)
	return id, ok && id != "" && !strings.Contains(id, "/")
}
