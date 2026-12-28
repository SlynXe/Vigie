package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata"
)

const usage = `Utilisation :
  vigie serve                          lance l'application (par défaut)
  vigie agent                          agent d'une autre machine (VIGIE_TOKEN et VIGIE_SERVER ou VIGIE_LISTEN)
  vigie agent-docker                   relève les conteneurs pour l'agent (sans réseau)
  vigie systeme liste                  liste les autres systèmes
  vigie systeme ajouter -nom N [-adresse http://IP:8096]   crée un système et écrit son jeton
  vigie systeme supprimer -nom N
  vigie version                        affiche la version
  vigie passwd                         crée le compte ou change le mot de passe
  vigie alertes on|off|test            active, coupe ou essaie les alertes Discord
  vigie sonde liste                    liste les sondes
  vigie sonde ajouter -nom N -type T -cible C [-groupe G -intervalle 60 -essais 2 -reessai 60]
  vigie sonde supprimer -nom N
  vigie import-kuma <kuma.db>          reprend les sondes d'Uptime Kuma
  vigie import-sunpanel <database.db>  reprend les cartes de Sun-Panel
`

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func main() {
	log.SetFlags(log.LstdFlags)
	args := os.Args[1:]
	cmd := "serve"
	if len(args) > 0 {
		cmd, args = args[0], args[1:]
	}
	if err := run(cmd, args); err != nil {
		fmt.Fprintln(os.Stderr, say("Erreur :"), translate(language(), err))
		os.Exit(1)
	}
}

func run(cmd string, args []string) error {
	setLanguage(os.Getenv("VIGIE_LANG"))
	dockerSnapshot = os.Getenv("VIGIE_DOCKER_SNAPSHOT")
	addr := env("VIGIE_ADDR", ":8095")
	dir := env("VIGIE_DATA", "data")
	switch cmd {
	case "agent-docker":
		return runCollector()
	case "agent":
		if os.Getenv("GOGC") == "" {
			debug.SetGCPercent(50)
		}
		return runAgent()
	case "version":
		fmt.Println(version)
		return nil
	case "healthcheck":
		return healthcheck(addr)
	case "help", "-h", "--help":
		fmt.Print(say(usage))
		return nil
	case "serve", "passwd", "alertes", "sonde", "systeme", "import-kuma", "import-sunpanel":
	default:
		fmt.Print(say(usage))
		return errorf("commande inconnue : %s", cmd)
	}
	st, err := OpenStore(dir)
	if err != nil {
		return err
	}
	defer st.Close()
	setLanguage(st.Setting("language", os.Getenv("VIGIE_LANG")))

	switch cmd {
	case "passwd":
		return passwd(st)
	case "alertes":
		return alerts(st, args)
	case "sonde":
		return sonde(st, args)
	case "systeme":
		return systeme(st, args)
	case "import-kuma", "import-sunpanel":
		if len(args) != 1 {
			return errors.New("indique le fichier à importer")
		}
		if cmd == "import-kuma" {
			return ImportKuma(st, args[0], os.Stdout)
		}
		return ImportSunPanel(st, args[0], os.Stdout)
	}
	return serve(st, addr, dir)
}

func serve(st *Store, addr, dir string) error {
	if os.Getenv("GOGC") == "" {
		debug.SetGCPercent(50)
	}
	if os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(48 << 20)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	notify := NewNotifier(st)
	engine := NewEngine(st, notify.Wake)
	metrics := NewMetrics(dir)
	app := &Server{st: st, engine: engine, notify: notify, metrics: metrics, info: readHostInfo(), dataDir: dir}
	if err := app.prepareSetup(); err != nil {
		return err
	}
	handler := app.Handler()
	srv := webServer(addr, handler)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	var secure *http.Server
	if httpsAddr := os.Getenv("VIGIE_HTTPS_ADDR"); httpsAddr != "" {
		pair, own, err := tlsCertificate(dir, time.Now())
		if err != nil {
			return err
		}
		secureListener, err := net.Listen("tcp", httpsAddr)
		if err != nil {
			return err
		}
		secure = webServer(httpsAddr, handler)
		secure.TLSConfig = &tls.Config{Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS12}
		go func() {
			if err := secure.ServeTLS(secureListener, "", ""); !errors.Is(err, http.ErrServerClosed) {
				log.Print(say("HTTPS arrêté : %v", err))
				stop()
			}
		}()
		log.Print(say("HTTPS ouvert sur %s", httpsAddr))
		if own {
			log.Print(say("empreinte SHA-256 du certificat auto-signé : %s", fingerprint(pair)))
		}
	}
	go notify.Run(ctx)
	go engine.Run(ctx)
	go app.PollAgents(ctx)
	go app.PollGames(ctx)
	go app.PollUpdates(ctx)
	go app.WatchAlarms(ctx)
	go metrics.Run(ctx, st)
	go new(Usage).Record(ctx, st)
	go func() {
		<-ctx.Done()
		sh, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sh)
		if secure != nil {
			_ = secure.Shutdown(sh)
		}
	}()
	log.Print(say("Vigie écoute sur %s", addr))
	if dockerSnapshot == "" && !dockerAvailable() {
		log.Print(say("Docker non accessible : la consommation par conteneur et les sondes « conteneur » sont désactivées"))
	}
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func webServer(addr string, handler http.Handler) *http.Server {
	return &http.Server{
		Addr: addr, Handler: handler,
		ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10,
		WriteTimeout: 60 * time.Second, IdleTimeout: 60 * time.Second,
	}
}

func healthcheck(addr string) error {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 5 * time.Second}
	res, err := client.Get("http://127.0.0.1:" + port + "/healthz")
	if err != nil {
		return err
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return errorf("état %d", res.StatusCode)
	}
	return nil
}

func passwd(st *Store) error {
	in := bufio.NewReader(os.Stdin)
	line := func(prompt string) (string, error) {
		fmt.Print(prompt)
		s, err := in.ReadString('\n')
		if err != nil && !(errors.Is(err, io.EOF) && s != "") {
			return "", errors.New("saisie interrompue")
		}
		return strings.TrimRight(s, "\r\n"), nil
	}
	user, err := line(say("Nom d'utilisateur [admin] : "))
	if err != nil {
		return err
	}
	if user == "" {
		user = "admin"
	}
	restore, terminal := disableEcho()
	defer restore()
	pass, err := line(say("Mot de passe (8 caractères au moins) : "))
	if err != nil {
		return err
	}
	if terminal {
		fmt.Println()
		again, err := line(say("Encore une fois : "))
		fmt.Println()
		if err != nil {
			return err
		}
		if again != pass {
			return errors.New("les deux saisies sont différentes")
		}
	}
	if err := st.SetPassword(user, pass); err != nil {
		return err
	}
	fmt.Print(say("\nCompte « %s » enregistré.\n", user))
	return nil
}

func alerts(st *Store, args []string) error {
	if len(args) != 1 {
		return errors.New("utilisation : vigie alertes on|off|test")
	}
	switch args[0] {
	case "on", "off":
		v := "0"
		if args[0] == "on" {
			v = "1"
		}
		if err := st.SetSetting("alerts_enabled", v); err != nil {
			return err
		}
		fmt.Println(say("Alertes : %s", args[0]))
		return nil
	case "test":
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := NewNotifier(st).SendTest(ctx, 0); err != nil {
			return err
		}
		fmt.Println(say("Message de test envoyé."))
		return nil
	}
	return errors.New("utilisation : vigie alertes on|off|test")
}

func sonde(st *Store, args []string) error {
	if len(args) == 0 {
		return errors.New("utilisation : vigie sonde liste|ajouter|supprimer")
	}
	m := NewMonitor()
	fs := flag.NewFlagSet("sonde", flag.ContinueOnError)
	fs.StringVar(&m.Name, "nom", "", "nom de la sonde")
	fs.StringVar(&m.Type, "type", "", "http, tcp, ping ou docker")
	fs.StringVar(&m.Target, "cible", "", "adresse, hôte:port, hôte ou conteneur")
	fs.StringVar(&m.Group, "groupe", "", "groupe")
	fs.IntVar(&m.Interval, "intervalle", m.Interval, "secondes entre deux essais")
	fs.IntVar(&m.Retries, "essais", m.Retries, "nouveaux essais avant « hors ligne »")
	fs.IntVar(&m.RetryInterval, "reessai", m.RetryInterval, "secondes avant un nouvel essai")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	list, err := st.Monitors()
	if err != nil {
		return err
	}
	switch args[0] {
	case "liste":
		for _, x := range list {
			fmt.Printf("%-4d %-8s %-28s %-7s %s\n", x.ID, x.Status, x.Name, x.Type, publicTarget(x.Target))
		}
		return nil
	case "ajouter":
		if err := st.SaveMonitor(&m); err != nil {
			return err
		}
		fmt.Println(say("Sonde ajoutée : %s", m.Name))
		return nil
	case "supprimer":
		for _, x := range list {
			if x.Name == m.Name {
				fmt.Println(say("Sonde supprimée : %s", x.Name))
				return st.DeleteMonitor(x.ID)
			}
		}
		return errorf("aucune sonde nommée %q", m.Name)
	}
	return errors.New("utilisation : vigie sonde liste|ajouter|supprimer")
}

func systeme(st *Store, args []string) error {
	bad := errors.New("utilisation : vigie systeme liste|ajouter|supprimer")
	if len(args) == 0 {
		return bad
	}
	fs := flag.NewFlagSet("systeme", flag.ContinueOnError)
	name := fs.String("nom", "", "nom de la machine")
	address := fs.String("adresse", "", "adresse de l'agent, si Vigie doit aller chercher les mesures")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	list, err := st.Systems(time.Now())
	if err != nil {
		return err
	}
	switch args[0] {
	case "liste":
		for _, x := range list {
			state := say("hors ligne")
			if x.Online {
				state = say("en ligne")
			}
			fmt.Printf("%-4d %-12s %s\n", x.ID, state, x.Name)
		}
		return nil
	case "ajouter":
		_, token, err := st.AddSystem(*name, *address)
		if err != nil {
			return err
		}
		fmt.Println(token)
		return nil
	case "supprimer":
		for _, x := range list {
			if x.Name == *name {
				fmt.Println(say("Système supprimé : %s", x.Name))
				return st.DeleteSystem(x.ID)
			}
		}
		return errorf("aucun système nommé %q", *name)
	}
	return bad
}
