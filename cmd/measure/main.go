// Preliminary serial latency of one signed-in read, GET /orders/wallet, under
// up to three conditions measured in rotating order: standalone (the Orders
// service called directly with identity headers set by hand), built-in
// protection (a second stack whose Orders checks the token itself) and behind
// APIWard (the gateway's data address). Every answer must be the same
// successful wallet, else nothing is emitted.

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/Alex-Zechariah-02/fetch/internal/ports"
	"github.com/Alex-Zechariah-02/fetch/internal/services"
)

// dataBase is the gateway's data address before EAT_PORT_OFFSET, as
// cmd/demo/main.go lists it; TestDemoAddressesMatch fails when they part.
const dataBase = "127.0.0.2:9480"

// warmupRounds are measured but not kept, one per condition order.
const (
	warmupRounds  = 3
	maxSamples    = 50
	maxOffset     = 50_000
	minConditions = 2
	loginLimit    = 64 << 10
	walletLimit   = 4 << 10
)

// The measured conditions: no protection, Fetch's built-in checks, and the gateway.
const (
	directName  = "direct"
	builtinName = "builtin"
	gatewayName = "gateway"
)

// The refusals of run's arguments, before anything is sent.
var (
	errArguments  = fmt.Errorf("use 1 to %d samples, a built-in offset of -1 to %d and no positional arguments", maxSamples, maxOffset)
	errAccount    = fmt.Errorf("choose one of %s", strings.Join(customers, ", "))
	errSameOffset = errors.New("-builtin-offset is EAT_PORT_OFFSET: the built-in stack must run at another offset than the gateway's")
)

// customers are the seeded CUSTOMER accounts, the only ones run signs in as.
var customers = customerIDs()

func customerIDs() []string {
	var ids []string
	for _, user := range services.Users() {
		if slices.Contains(user.Roles, "CUSTOMER") {
			ids = append(ids, user.ID)
		}
	}
	return ids
}

type latency struct {
	MeanMS float64 `json:"mean_ms"`
	P50MS  float64 `json:"p50_ms"`
	P95MS  float64 `json:"p95_ms"`
}
type measurement struct {
	At               time.Time `json:"at"`
	Label            string    `json:"label"`
	Account          string    `json:"account"`
	Samples          int       `json:"samples"`
	WarmupRounds     int       `json:"warmup_rounds"`
	Concurrency      int       `json:"concurrency"`
	Order            string    `json:"order"`
	Direct           latency   `json:"direct"`
	Builtin          *latency  `json:"builtin,omitempty"`
	Gateway          latency   `json:"gateway"`
	DirectSamplesMS  []float64 `json:"direct_samples_ms"`
	BuiltinSamplesMS []float64 `json:"builtin_samples_ms,omitempty"`
	GatewaySamplesMS []float64 `json:"gateway_samples_ms"`
	Clock            string    `json:"clock"`
	ClockFrequencyHz float64   `json:"clock_frequency_hz"`
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "measure:", err)
		os.Exit(1)
	}
}

func run(args []string, output io.Writer) error {
	flags := flag.NewFlagSet("measure", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	samples := flags.Int("samples", 30, fmt.Sprintf("measured rounds (1 to %d)", maxSamples))
	account := flags.String("account", "cust-001", "seeded customer, once per quota window")
	builtin := flags.Int("builtin-offset", -1, "port offset of a running demo up -local stack to measure too (-1: none)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	// 50 rounds and the warm-ups stay under the wallet's 60 calls a minute an
	// account; offset 50000 keeps the highest port (9505) below 65536.
	if flags.NArg() != 0 || *samples < 1 || *samples > maxSamples || *builtin < -1 || *builtin > maxOffset {
		return errArguments
	}
	email := ""
	for _, user := range services.Users() {
		if user.ID == *account && slices.Contains(user.Roles, "CUSTOMER") {
			email = user.Email
		}
	}
	if email == "" {
		return errAccount
	}
	offset, err := ports.Read()
	if err != nil {
		return err
	}
	data, err := ports.Offset(dataBase, offset)
	if err != nil {
		return err
	}
	orders, err := apiAddress("orders", offset)
	if err != nil {
		return err
	}
	// The built-in stack runs beside the gateway's: at the same offset it would be the same ports.
	if *builtin >= 0 && uint16(*builtin) == offset {
		return errSameOffset
	}
	// A stack that stalls on dial or headers fails the run at 2 s instead of hanging it.
	// Rounds run in turn over at most three origins, so one idle connection each, closed after 10 s.
	transport := &http.Transport{Proxy: nil, DialContext: (&net.Dialer{Timeout: 2 * time.Second}).DialContext, ResponseHeaderTimeout: 2 * time.Second, MaxIdleConns: 3, MaxIdleConnsPerHost: 1, IdleConnTimeout: 10 * time.Second}
	// A wallet read from send to end of body fails at 5 s rather than waiting longer.
	client := &http.Client{Timeout: 5 * time.Second, Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	token, err := login(client, "http://"+data, email)
	if err != nil {
		return err
	}
	conditions := []condition{{directName, "http://" + orders, ""}}
	if *builtin >= 0 {
		// The built-in stack is called directly, as its APIs are, with a
		// token from its own Accounts: its keys differ from the gateway's.
		accounts, err := apiAddress("accounts", uint16(*builtin))
		if err != nil {
			return err
		}
		local, err := login(client, "http://"+accounts, email)
		if err != nil {
			return err
		}
		builtinOrders, err := apiAddress("orders", uint16(*builtin))
		if err != nil {
			return err
		}
		conditions = append(conditions, condition{builtinName, "http://" + builtinOrders, local})
	}
	conditions = append(conditions, condition{gatewayName, "http://" + data, token})
	result, err := measure(client, conditions, *account, *samples)
	if err != nil {
		return err
	}
	return json.NewEncoder(output).Encode(result)
}

// An unknownService is a name that services.Listeners does not hold.
type unknownService string

func (name unknownService) Error() string {
	return "Fetch has no service named " + string(name)
}

// apiAddress returns the API address of the named service at a port offset.
func apiAddress(name string, offset uint16) (string, error) {
	listener, found := services.ListenerOf(name)
	if !found {
		return "", unknownService(name)
	}
	return ports.Offset(listener.API, offset)
}

// login signs in at origin's Accounts and returns the token; credentials
// never reach the output.
func login(client *http.Client, origin, email string) (string, error) {
	credentials, err := json.Marshal(map[string]string{"email": email, "password": services.DemoPassword})
	if err != nil {
		return "", err
	}
	request, err := http.NewRequest(http.MethodPost, origin+"/accounts/login", bytes.NewReader(credentials))
	if err != nil {
		return "", err
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		return "", fmt.Errorf("Accounts login at %s did not answer: %w", origin, err)
	}
	// A sign-in answer is a token and a profile; 64 KiB (one byte more read
	// to see an overrun) bounds a wrong service's reply.
	body, readErr := io.ReadAll(io.LimitReader(response.Body, loginLimit+1))
	readErr = errors.Join(readErr, response.Body.Close())
	var reply struct {
		Token string `json:"token"`
		User  struct {
			Email string `json:"email"`
		} `json:"user"`
	}
	// A profile for another account would compare two wallets under one label.
	if readErr != nil || len(body) > loginLimit || response.StatusCode != http.StatusOK || json.Unmarshal(body, &reply) != nil || reply.Token == "" || reply.User.Email != email {
		return "", errors.New("Accounts login failed; no measurement emitted")
	}
	return reply.Token, nil
}

// measure times one wallet read per condition per round, starting each round
// with the next condition in turn so no condition always goes first.
func measure(client *http.Client, conditions []condition, subject string, samples int) (measurement, error) {
	if samples < 1 || samples > maxSamples || len(conditions) < minConditions {
		return measurement{}, fmt.Errorf("sample count is outside 1 to %d or fewer than %d conditions", maxSamples, minConditions)
	}
	clock, err := newSampleClock()
	if err != nil {
		return measurement{}, err
	}
	times := make([][]float64, len(conditions))
	for i := range times {
		times[i] = make([]float64, 0, samples)
	}
	// One balance for the whole run: every answer of every round is the same wallet.
	var balance *int64
	for round := 0; round < samples+warmupRounds; round++ {
		for k := range conditions {
			i := (round + k) % len(conditions)
			elapsed, value, err := wallet(client, conditions[i], subject, clock)
			if err != nil {
				return measurement{}, err
			}
			if balance != nil && *balance != value {
				return measurement{}, errors.New("wallet changed or answers differ; no measurement emitted")
			}
			balance = &value
			if round >= warmupRounds {
				times[i] = append(times[i], elapsed)
			}
		}
	}
	result := measurement{At: time.Now().UTC(), Label: "preliminary", Account: subject, Samples: samples, WarmupRounds: warmupRounds, Concurrency: 1, Clock: clock.name, ClockFrequencyHz: clock.frequency}
	for i, c := range conditions {
		result.Order += c.name + " "
		switch c.name {
		case directName:
			result.Direct, result.DirectSamplesMS = summarize(times[i]), times[i]
		case builtinName:
			summary := summarize(times[i])
			result.Builtin, result.BuiltinSamplesMS = &summary, times[i]
		case gatewayName:
			result.Gateway, result.GatewaySamplesMS = summarize(times[i]), times[i]
		}
	}
	result.Order = "rotating from: " + result.Order[:len(result.Order)-1]
	return result, nil
}

func summarize(values []float64) latency {
	ordered := make([]float64, len(values))
	copy(ordered, values)
	slices.Sort(ordered)
	sum := 0.0
	for _, value := range values {
		sum += value
	}
	return latency{MeanMS: sum / float64(len(values)), P50MS: ordered[int(math.Ceil(float64(len(values))*.50))-1], P95MS: ordered[int(math.Ceil(float64(len(values))*.95))-1]}
}
