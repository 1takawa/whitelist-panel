package panel

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"time"

	"anypanel2/internal/model"
)

// ActivateInput is a paid subscription that has to start on an existing client, typically one that began as a test.
type ActivateInput struct {
	Days    int    `json:"days"`    // how long the payment buys
	OrderID string `json:"orderId"` // the payment's number: an order is applied once, however many times it is reported
	// Name replaces the client's name. Empty: a test client «trial_tg<id>» becomes «user_tg<id>», any other keeps its name.
	Name string `json:"name"`
	// TotalBytes sets the traffic limit (0 = unlimited). Absent: the limit stays as it was.
	TotalBytes *int64 `json:"totalBytes"`
}

// ActivateResult says what happened: Applied is false when the order had been applied before.
type ActivateResult struct {
	Client  *model.Client `json:"client"`
	Applied bool          `json:"applied"`
	Renamed bool          `json:"renamed"`
	Warning string        `json:"warning,omitempty"`
}

var orderIDRe = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,64}$`)

const maxOrders = 50 // order numbers remembered per client

// ActivateClient turns a client into a paying one: the test mark goes, the client is switched on, the subscription is
// extended by the days bought (from the end of the current period, or from today when it has run out), and a test name is
// replaced by the paid one with the client's history moved along. The subscription link, keys and devices stay as they were.
func (s *Service) ActivateClient(ctx context.Context, id string, in ActivateInput) (*ActivateResult, error) {
	if in.Days < 1 || in.Days > 3650 {
		return nil, invalid("days must be 1–3650")
	}
	in.OrderID = strings.TrimSpace(in.OrderID)
	if in.OrderID != "" && !orderIDRe.MatchString(in.OrderID) {
		return nil, invalid("order id must be 1–64 characters: letters, digits and _ . : -")
	}
	if in.TotalBytes != nil && *in.TotalBytes < 0 {
		return nil, invalid("traffic limit cannot be negative")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	old, err := s.Store.GetClient(ctx, id)
	if err != nil {
		return nil, err
	}
	if in.OrderID != "" && slices.Contains(old.Orders, in.OrderID) {
		return &ActivateResult{Client: old}, nil // the same payment reported again
	}

	c := *old
	if name := strings.TrimSpace(in.Name); name != "" {
		c.Email = name
	} else if rest, ok := strings.CutPrefix(old.Email, "trial_tg"); ok && rest != "" {
		c.Email = "user_tg" + rest
	}
	now := s.Now().UTC()
	base := now
	if old.ExpiryAt != nil && old.ExpiryAt.After(now) {
		base = *old.ExpiryAt // paying during the period adds to what is left
	}
	end := base.Add(time.Duration(in.Days) * 24 * time.Hour)
	c.ExpiryAt, c.Trial, c.Enable = &end, false, true
	if in.TotalBytes != nil {
		c.TotalBytes = *in.TotalBytes
	}
	if in.OrderID != "" {
		c.Orders = append(slices.Clone(old.Orders), in.OrderID)
		if len(c.Orders) > maxOrders {
			c.Orders = c.Orders[len(c.Orders)-maxOrders:]
		}
	}
	if err := normalizeClient(&c); err != nil {
		return nil, err
	}
	if err := s.putClient(ctx, c); err != nil {
		return nil, err
	}
	res := &ActivateResult{Client: &c, Applied: true, Renamed: c.Email != old.Email}
	s.pushPaid(c, in.Days, !old.Trial && old.Status(now) == "active")
	if res.Renamed {
		if err := s.Store.RenameClientHistory(ctx, old.Email, c.Email); err != nil {
			res.Warning = "имя изменено, но историю трафика перенести не удалось: " + err.Error()
		}
	}
	if c.Exhausted() {
		res.Warning = strings.TrimSpace(res.Warning + " Лимит трафика исчерпан: передайте totalBytes, иначе клиент остаётся заблокированным.")
	}
	return res, wrapApply(s.applyLocked(ctx, false))
}
