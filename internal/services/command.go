// The command line of one Fetch service or Accounts: its addresses, control
// secret, internal call keys, signing settings, internal call origins, the API's TLS files, the gateway's
// public keys and the folder of built-in protection.

package services

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/Alex-Zechariah-02/fetch/internal/guard"
	"github.com/Alex-Zechariah-02/fetch/internal/ports"
	"github.com/Alex-Zechariah-02/fetch/internal/trusted"
)

const minArchive = 64 << 20

var (
	errUnknownService  = errors.New("choose a known service")
	errAccountsCommand = errors.New("use the accounts command for Fetch Accounts")
	errNoCalls         = errors.New("makes and takes no internal calls: do not give -keys")
	errKeysRequired    = errors.New("needs -keys, the folder of its internal call keys")
)

// Listener is one Fetch API's default loopback addresses before
// EAT_PORT_OFFSET: its API and, 100 ports above, its control listener.
type Listener struct {
	Name, API, Control string
}

// Listeners returns the services' default addresses in demonstration start order.
func Listeners() []Listener {
	return []Listener{
		{"inventory", "127.0.0.1:9501", "127.0.0.1:9601"},
		{"orders", "127.0.0.1:9502", "127.0.0.1:9602"},
		{"reports", "127.0.0.1:9503", "127.0.0.1:9603"},
		{"support", "127.0.0.1:9504", "127.0.0.1:9604"},
		{"accounts", "127.0.0.1:9505", "127.0.0.1:9605"},
	}
}

func ListenerOf(name string) (Listener, bool) {
	entries := Listeners()
	at := slices.IndexFunc(entries, func(l Listener) bool { return l.Name == name })
	if at < 0 {
		return Listener{}, false
	}
	return entries[at], true
}

func addressOr(value, base string, offset uint16) (string, error) {
	if value != "" {
		return value, nil
	}
	return ports.Offset(base, offset)
}

// calleeURL is the internal HTTP origin of the service name calls: the
// given address when the operator set one, else the callee's default API
// listener at the port offset; a service that calls none has none.
func calleeURL(name, given string, offset uint16) (string, error) {
	if given != "" {
		return given, nil
	}
	callee, calls := Callee(name)
	if !calls {
		return "", nil
	}
	listener, found := ListenerOf(callee)
	if !found {
		return "", errUnknownService
	}
	address, err := ports.Offset(listener.API, offset)
	if err != nil {
		return "", err
	}
	return "http://" + address, nil
}

// Main is the whole program of a service command: Command with the process's
// arguments until an interrupt or SIGTERM. An error exits with status 1.
func Main(fixedName string) {
	// Ignored so a closed reader of stderr gives an error, not SIGPIPE's kill.
	signal.Ignore(syscall.SIGPIPE)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err := Command(ctx, fixedName, os.Args[1:], os.Stdout)
	if err != nil {
		guard.Report("%s: %v", cmp.Or(fixedName, "services"), err)
	}
	guard.Flush(20 * time.Millisecond)
	if err != nil {
		os.Exit(1)
	}
}

// Command starts one service. Explicit addresses are already resolved by the
// operator; defaults apply the process port offset exactly once.
func Command(ctx context.Context, fixedName string, args []string, output io.Writer) error {
	flags := flag.NewFlagSet("services", flag.ContinueOnError)
	flags.SetOutput(output)
	name := fixedName
	if fixedName == "" {
		flags.StringVar(&name, "service", "", "inventory, orders, reports or support")
	}
	listen := flags.String("listen", "", "API address: loopback, or another literal IP address with the three TLS settings")
	control := flags.String("control", "", "control loopback address")
	var ingress Ingress
	flags.StringVar(&ingress.Certificate, "tls-cert", "", "API certificate chain (PEM)")
	flags.StringVar(&ingress.Key, "tls-key", "", "API private key (PEM)")
	flags.StringVar(&ingress.ClientCA, "client-ca", "", "CA certificate (PEM) of the only client certificates the API admits: the gateway's")
	secretFile := flags.String("control-secret", "", "control listener secret file (receipts, state and reset)")
	keysFolder := flags.String("keys", "", "folder of the internal call key files: "+KeyFile("<service>")+" for this service's own calls and for each service that calls it")
	inventoryURL := flags.String("inventory", "", "Inventory internal HTTP origin")
	ordersURL := flags.String("orders", "", "Orders internal HTTP origin")
	signingFile := flags.String("signing-settings", "", "Accounts signing settings file")
	protection := flags.String("local-security", "", "built-in protection: check tokens, roles, blocked accounts, rates and bodies here, with the trusted keys and blocked list in this folder and the security log written there")
	trustedProxy := flags.String("local-security-trusted-proxy", "", "literal IP address of the proxy whose X-Forwarded-For header built-in protection trusts; empty trusts none")
	var storage guard.Storage
	flags.StringVar(&storage.Archive, "local-security-archive", "", "folder rotated security log files are compressed into (default: archive in the -local-security folder)")
	flags.Int64Var(&storage.ArchiveBytes, "local-security-archive-bytes", guard.DefaultArchiveBytes, "size bound of this API's archived security log files; the oldest is deleted after a record of it")
	whenFull := flags.String("local-security-when-full", "evict_oldest", "evict_oldest deletes the oldest security log files, each after a record of it; refuse deletes nothing and refuses requests once the log folder is full")
	gatewayKey := flags.String("gateway-key", "", "the gateway's public keys (JSON Web Key Set, from gateway jwks): answer only requests carrying the gateway's signed identity assertion")
	measure := flags.Bool("measure", false, fmt.Sprintf("measurement mode: receipts kept as counts with no cap, and the accounts load-0001 to load-%04d seeded", LoadAccounts))
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected arguments")
	}
	if *whenFull != "evict_oldest" && *whenFull != "refuse" {
		return fmt.Errorf("-local-security-when-full must be evict_oldest or refuse")
	}
	if storage.ArchiveBytes < minArchive {
		return fmt.Errorf("-local-security-archive-bytes must be at least %d MiB", minArchive>>20)
	}
	if storage.Archive != "" && !filepath.IsAbs(storage.Archive) {
		return fmt.Errorf("-local-security-archive must be an absolute path")
	}
	storage.Refuse = *whenFull == "refuse"
	own, found := ListenerOf(name)
	if !found {
		return errUnknownService
	}
	if fixedName == "" && name == "accounts" {
		return errAccountsCommand
	}
	offset, err := ports.Read()
	if err != nil {
		return err
	}
	if *listen, err = addressOr(*listen, own.API, offset); err != nil {
		return err
	}
	if *control, err = addressOr(*control, own.Control, offset); err != nil {
		return err
	}
	// The address flag of the service name calls, named after the callee,
	// defaults to the callee's own listener.
	if callee, calls := Callee(name); calls {
		target := flags.Lookup(callee)
		if target == nil {
			return fmt.Errorf("%s takes no -%s address flag", name, callee)
		}
		url, err := calleeURL(name, target.Value.String(), offset)
		if err != nil {
			return err
		}
		if err := target.Value.Set(url); err != nil {
			return err
		}
	}
	secret, err := readBoundedFile(*secretFile, trusted.Private)
	if err != nil {
		return fmt.Errorf("reading the control secret: %w", err)
	}
	secret = []byte(strings.TrimSpace(string(secret)))
	// Checked before the service starts, so a refused secret prints no starting line.
	if err := checkSecret(secret); err != nil {
		return err
	}
	keys, err := commandKeys(*keysFolder, name)
	if err != nil {
		return err
	}
	service, err := New(ctx, Config{Name: name, Keys: keys, InventoryURL: *inventoryURL, OrdersURL: *ordersURL, SigningSettingsFile: *signingFile, Protection: *protection, TrustedProxy: *trustedProxy, Storage: storage, GatewayKey: *gatewayKey, Measure: *measure})
	if err != nil {
		return err
	}
	transport := "HTTP"
	if ingress != (Ingress{}) {
		transport = "TLS, client certificate required"
	}
	if *protection != "" {
		transport += ", built-in protection"
	}
	if *gatewayKey != "" {
		transport += ", gateway assertion required, key IDs " + strings.Join(service.gateway.keyIDs(), " ")
	}
	if *protection == "" && *gatewayKey == "" {
		transport += ", standalone (unprotected): identity headers are trusted as sent"
	}
	if *measure {
		transport += ", measurement mode"
	}
	bound, err := Bind(service, *listen, *control, ingress)
	if err != nil {
		service.close()
		return errors.Join(err, service.closeError)
	}
	if _, err := fmt.Fprintf(output, "starting %s; api %s (%s); control %s\n", name, bound.API(), transport, bound.Control()); err != nil {
		service.close()
		return errors.Join(err, bound.Close(), service.closeError)
	}
	return Run(ctx, service, bound, secret)
}

// commandKeys reads service name's internal call keys from folder, which a
// service that makes and takes no internal calls (Accounts) must not name.
func commandKeys(folder, name string) (map[string][]byte, error) {
	if len(needs(name)) == 0 {
		if folder != "" {
			return nil, fmt.Errorf("%s %w", name, errNoCalls)
		}
		return nil, nil
	}
	if folder == "" {
		return nil, fmt.Errorf("%s %w", name, errKeysRequired)
	}
	return ReadKeys(folder, name)
}
