package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
)

var instanceLanguage atomic.Value

func normalizeLanguage(l string) string {
	if strings.HasPrefix(strings.ToLower(l), "fr") {
		return "fr"
	}
	return "en"
}

func setLanguage(l string) { instanceLanguage.Store(normalizeLanguage(l)) }

func language() string {
	if l, ok := instanceLanguage.Load().(string); ok {
		return l
	}
	return "en"
}

func sayIn(lang, format string, args ...any) string {
	if lang == "en" {
		if translated, ok := english[format]; ok {
			format = translated
		}
	}
	if len(args) == 0 {
		return format
	}
	args = slices.Clone(args)
	for i, a := range args {
		if err, ok := a.(error); ok {
			args[i] = translate(lang, err)
			format = strings.ReplaceAll(format, "%w", "%s")
		}
	}
	return fmt.Sprintf(format, args...)
}

func say(format string, args ...any) string { return sayIn(language(), format, args...) }

type localized struct {
	format string
	args   []any
}

func errorf(format string, args ...any) error { return &localized{format, args} }

func (e *localized) Error() string { return fmt.Errorf(e.format, e.args...).Error() }

func (e *localized) Unwrap() []error {
	var wrapped []error
	for _, a := range e.args {
		if err, ok := a.(error); ok {
			wrapped = append(wrapped, err)
		}
	}
	return wrapped
}

func translate(lang string, err error) string {
	var l *localized
	if !errors.As(err, &l) {
		return sayIn(lang, err.Error())
	}
	return sayIn(lang, l.format, append([]any(nil), l.args...)...)
}

var english = map[string]string{
	"en http, la clé circulerait en clair : utilise https (http n'est accepté que sur un réseau privé)":   "over http the key would travel unencrypted: use https (http is only accepted on a private network)",
	"en http, le jeton circulerait en clair : utilise https (http n'est accepté que sur un réseau privé)": "over http the token would travel unencrypted: use https (http is only accepted on a private network)",
	"Serveur de jeu": "Game server", "Serveur de jeu arrêté": "Game server stopped", "Serveur de jeu relancé": "Game server running again",
	"Le serveur s'est arrêté": "The server has stopped", "Le serveur tourne à nouveau": "The server is running again",
	"lecture des panels : %v": "reading panels: %v", "10 panels au maximum": "10 panels at most", "reprise du panel : %w": "panel migration: %w",
	"adresse du panel illisible (exemple : https://panel.exemple.com)": "unreadable panel address (example: https://panel.example.com)",
	"panel injoignable : %s":                                                "panel unreachable: %s",
	"ce n'est pas l'API d'un panel Pterodactyl":                             "this is not the API of a Pterodactyl panel",
	"le panel redirige : indique son adresse définitive (souvent en https)": "the panel redirects: give its final address (often https)",
	"le panel a refusé la clé (%d)":                                         "the panel rejected the key (%d)",
	"aucune API à cette adresse (404)":                                      "no API at this address (404)",
	"le panel a répondu %d":                                                 "the panel answered %d",
	"Le panel Pterodactyl ne répond pas":                                    "The Pterodactyl panel is not responding",
	"saisis la clé API du panel":                                            "enter the panel API key",
	"c'est une clé « Application » : il faut une clé « client », créée dans Account > API Credentials": "this is an “Application” key: a “client” key is needed, created in Account > API Credentials",
	"clé API illisible": "unreadable API key",
	"requête illisible": "unreadable request", "élément introuvable": "item not found", "connecte-toi pour modifier": "sign in to make changes",
	"connecte-toi pour voir": "sign in to view", "base indisponible": "database unavailable", "requête refusée": "request refused",
	"lecture impossible": "could not read", "consommation des services indisponible": "service usage unavailable", "période inconnue": "unknown period",
	"trop d'essais : réessaie dans quelques minutes": "too many attempts: try again in a few minutes",
	"nom d'utilisateur ou mot de passe incorrect":    "wrong username or password", "connexion impossible": "could not sign in",
	"il faut un nom d'utilisateur (40 caractères au maximum)": "a username is required (40 characters at most)",
	"le mot de passe doit faire entre 8 et 72 caractères":     "the password must be 8 to 72 characters long", "mot de passe actuel incorrect": "current password is wrong",
	"il faut un nom de catégorie (80 caractères au maximum)": "a category name is required (80 characters at most)", "catégorie introuvable": "category not found",
	"cette catégorie existe déjà": "this category already exists", "action inconnue": "unknown action",
	"ce n'est pas une adresse de webhook Discord": "this is not a Discord webhook address", "adresse illisible": "unreadable address",
	"adresse de webhook illisible": "unreadable webhook address", "adresse e-mail invalide": "invalid e-mail address",
	"le serveur de messagerie ne répond pas correctement": "the mail server does not answer properly", "le serveur ne propose pas STARTTLS": "the server does not offer STARTTLS",
	"l'adresse doit commencer par http:// ou https://":       "the address must start with http:// or https://",
	"jeton de bot invalide (donné par @BotFather)":           "invalid bot token (given by @BotFather)",
	"identifiant de discussion invalide (un nombre ou @nom)": "invalid chat identifier (a number or @name)",
	"serveur SMTP invalide":                                  "invalid SMTP server", "port SMTP invalide": "invalid SMTP port", "chiffrement inconnu": "unknown encryption",
	"adresse d'expéditeur invalide": "invalid sender address", "adresse de destinataire invalide": "invalid recipient address",
	"sujet ntfy invalide (lettres, chiffres, - et _)": "invalid ntfy topic (letters, digits, - and _)", "moyen d'alerte inconnu": "unknown alert channel",
	"valeur trop longue ou invalide": "value too long or invalid", "il faut un nom (40 caractères au maximum)": "a name is required (40 characters at most)",
	"20 moyens d'alerte au maximum": "20 alert channels at most", "aucun moyen d'alerte à essayer": "no alert channel to test",
	"codes HTTP invalides (exemple : 200-299,401)": "invalid HTTP codes (example: 200-299,401)", "liste trop longue": "list too long",
	"40 caractères au maximum": "40 characters at most", "image trop lourde (8 Mo au maximum)": "image too large (8 MB at most)",
	"format non reconnu (PNG, JPEG, WebP, GIF ou SVG)": "unrecognised format (PNG, JPEG, WebP, GIF or SVG)", "enregistrement impossible": "could not save",
	"un compte existe déjà : connecte-toi": "an account already exists: sign in", "il faut accepter la licence et les conditions": "you must accept the licence and the terms",
	"code d'installation incorrect (il est écrit dans les journaux de Vigie)": "wrong setup code (it is written in Vigie's logs)",
	"il faut un nom (80 caractères au maximum)":                               "a name is required (80 characters at most)", "texte trop long": "text too long",
	"la cible doit être de la forme hôte:port": "the target must look like host:port", "la cible doit être un nom d'hôte ou une adresse IP": "the target must be a host name or an IP address",
	"nom de conteneur invalide": "invalid container name", "type de sonde inconnu (http, tcp, ping ou docker)": "unknown monitor type (http, tcp, ping or docker)",
	"l'intervalle doit être entre 10 et 86400 secondes":                  "the interval must be between 10 and 86400 seconds",
	"le délai maximum doit être entre 1 et 120 secondes":                 "the timeout must be between 1 and 120 seconds",
	"le nombre de nouveaux essais doit être entre 0 et 10":               "retries must be between 0 and 10",
	"l'intervalle entre deux essais doit être entre 10 et 3600 secondes": "the retry interval must be between 10 and 3600 seconds",
	"il faut un titre (80 caractères au maximum)":                        "a title is required (80 characters at most)", "il faut au moins une adresse": "at least one address is required",
	"l'adresse de l'agent doit être de la forme http://adresse:8096": "the agent address must look like http://address:8096", "50 systèmes au maximum": "50 systems at most",
	"jeton inconnu": "unknown token", "jeton refusé par l'agent": "token refused by the agent", "réponse de l'agent illisible": "unreadable answer from the agent",
	"Docker a refusé la demande": "Docker refused the request", "le service a refusé le message": "the service refused the message",
	"la valeur doit être entre %d et %d": "the value must be between %d and %d", "adresse invalide (http:// ou https://) : %q": "invalid address (http:// or https://): %q",
	"%s : %w": "%s: %w", "%w (%d %s)": "%w (%d %s)", "%w (%d)": "%w (%d)", "le service a répondu %d": "the service answered %d",
	"le service demande d'attendre %s": "the service asks to wait %s", "service injoignable : %s": "service unreachable: %s",
	"serveur de messagerie injoignable : %s": "mail server unreachable: %s", "chiffrement refusé : %s": "encryption refused: %s",
	"identification refusée : %w": "authentication refused: %w", "l'agent a répondu %d": "the agent answered %d", "Vigie a répondu %d": "Vigie answered %d", "jeton refusé : vérifie VIGIE_TOKEN": "token refused: check VIGIE_TOKEN",

	"Plus de nouvelles depuis plus de %d min": "No news for more than %d min", "La machine répond à nouveau": "The machine answers again",
	"La machine fonctionne sur batterie": "The machine is running on battery", "La machine est de nouveau sur secteur": "The machine is back on mains power",
	"Sur batterie, %d %% restants": "On battery, %d%% left", "Disque rempli à %.0f %% (seuil : %d %%)": "Disk %.0f%% full (threshold: %d%%)",
	"Disque redescendu à %.0f %%": "Disk back down to %.0f%%", "%.0f °C (seuil : %d °C)": "%.0f °C (threshold: %d °C)", "Redescendue à %.0f °C": "Back down to %.0f °C",
	"Le certificat expire dans %d jour(s)": "The certificate expires in %d day(s)", "Nouveau certificat, valable %d jours": "New certificate, valid for %d days",

	"Port TCP": "TCP port", "Conteneur Docker": "Docker container", "Certificat HTTPS": "HTTPS certificate",
	"%d s": "%d s", "%d min": "%d min", "%d h %02d": "%d h %02d", "%d j %d h": "%d d %d h",
	"Coupure de courant": "Power cut", "Courant revenu": "Power back", "Disque presque plein": "Disk almost full", "Disque de nouveau normal": "Disk back to normal",
	"Température élevée": "High temperature", "Température redevenue normale": "Temperature back to normal", "Machine injoignable": "Machine unreachable",
	"De retour en ligne": "Back online", "Certificat bientôt expiré": "Certificate expiring soon", "Certificat renouvelé": "Certificate renewed", "Hors ligne": "Offline",
	"Le conteneur tourne à nouveau": "The container is running again", " : ": ": ", "Raison": "Reason", "Adresse": "Address", "Durée de la panne": "Outage duration",
	"Test des alertes": "Alert test", "Message d'essai demandé": "Test message requested", "message d'essai demandé": "test message requested",
	"02/01/2006 à 15:04:05": "02/01/2006 at 15:04:05", "Statut %s": "%s status", "discussion %s": "chat %s", "vers %s": "to %s",

	"Type de sonde inconnu": "Unknown monitor type", "Adresse invalide": "Invalid address", "Réponse HTTP %d (attendu : %s)": "HTTP %d answer (expected: %s)",
	"Port ouvert": "Port open", "Délai dépassé": "Timed out", "Nom de domaine introuvable": "Domain name not found", "Connexion refusée": "Connection refused",
	"Réseau ou hôte injoignable": "Network or host unreachable", "Connexion coupée par le serveur": "Connection closed by the server",
	"Certificat non reconnu": "Untrusted certificate", "Certificat émis pour un autre nom": "Certificate issued for another name",
	"Certificat expiré ou invalide": "Expired or invalid certificate", "Nom de conteneur invalide": "Invalid container name",
	"Accès à Docker non activé ou refusé": "Docker access disabled or refused", "Requête invalide": "Invalid request",
	"Conteneur introuvable": "Container not found", "Docker a répondu %d": "Docker answered %d", "Réponse de Docker illisible": "Unreadable answer from Docker",
	"Conteneur arrêté, état : %s": "Container stopped, state: %s", "Conteneur en mauvaise santé": "Container unhealthy", "Conteneur en cours de démarrage": "Container starting",
	"Conteneur en marche": "Container running", "Nom d'hôte introuvable (IPv4)": "Host name not found (IPv4)", "Ping non autorisé : %s": "Ping not allowed: %s",
	"Ping impossible : %s": "Ping failed: %s", "Pas de réponse au ping": "No ping reply", "Réponse au ping": "Ping reply",
	"Le ping n'est disponible que sous Linux": "Ping is only available on Linux",

	"Première installation : ouvre Vigie dans ton navigateur et saisis le code %s": "First setup: open Vigie in your browser and enter the code %s",
	"connexion refusée depuis %s": "sign-in refused from %s", "code d'installation refusé depuis %s": "setup code refused from %s",
	"Vigie écoute sur %s": "Vigie is listening on %s",
	"Docker non accessible : la consommation par conteneur et les sondes « conteneur » sont désactivées": "Docker not accessible: container usage and container monitors are disabled",
	"Agent Vigie : en attente de Vigie sur %s":                                                           "Vigie agent: waiting for Vigie on %s", "Agent Vigie : mesures envoyées à %s": "Vigie agent: sending metrics to %s",
	"Agent Vigie : relevé des conteneurs": "Vigie agent: reading containers", "envoi impossible : %v": "cannot send: %v", "envoi rétabli": "sending restored",
	"relevé impossible : %v": "cannot read containers: %v", "relevé rétabli": "container reading restored",
	"VIGIE_TOKEN est vide : crée le système dans les réglages de Vigie":       "VIGIE_TOKEN is empty: create the system in Vigie's settings",
	"il faut VIGIE_SERVER (adresse de Vigie) ou VIGIE_LISTEN (port d'écoute)": "VIGIE_SERVER (Vigie's address) or VIGIE_LISTEN (listening port) is required",
	"socket Docker inaccessible : vérifie le montage et DOCKER_GID":           "Docker socket not accessible: check the mount and DOCKER_GID",
	"purge : %v": "purge: %v", "lecture des sondes : %v": "reading monitors: %v", "sonde %q : %v": "monitor %q: %v",
	"sonde %q : changement d'état (%s)": "monitor %q: state changed (%s)", "enregistrement des mesures : %v": "saving metrics: %v",
	"alertes : %v": "alerts: %v", "alerte envoyée : %q (%s) vers %q": "alert sent: %q (%s) to %q", "alerte %q abandonnée pour %q : %v": "alert %q dropped for %q: %v",
	"alerte %q à renvoyer vers %q : %v": "alert %q to resend to %q: %v", "alertes de machine : %v": "machine alerts: %v", "alerte %s : %v": "alert %s: %v",
	"systèmes : %v": "systems: %v", "système %q : %v": "system %q: %v", "système %q : de nouveau joignable": "system %q: reachable again",
	"historique des conteneurs : %v": "container history: %v",

	"Erreur :": "Error:", "commande inconnue : %s": "unknown command: %s", "indique le fichier à importer": "give the file to import", "état %d": "status %d",
	"saisie interrompue": "input interrupted", "Nom d'utilisateur [admin] : ": "Username [admin]: ", "Mot de passe (8 caractères au moins) : ": "Password (at least 8 characters): ",
	"Encore une fois : ": "Once more: ", "les deux saisies sont différentes": "the two entries differ", "\nCompte « %s » enregistré.\n": "\nAccount “%s” saved.\n",
	"utilisation : vigie alertes on|off|test": "usage: vigie alertes on|off|test", "Alertes : %s": "Alerts: %s", "Message de test envoyé.": "Test message sent.",
	"utilisation : vigie sonde liste|ajouter|supprimer": "usage: vigie sonde liste|ajouter|supprimer", "Sonde ajoutée : %s": "Monitor added: %s",
	"Sonde supprimée : %s": "Monitor deleted: %s", "aucune sonde nommée %q": "no monitor named %q",
	"utilisation : vigie systeme liste|ajouter|supprimer": "usage: vigie systeme liste|ajouter|supprimer", "Système supprimé : %s": "System deleted: %s",
	"aucun système nommé %q": "no system named %q", "en ligne": "online", "hors ligne": "offline",
	"Docker ne répond pas : %s":       "Docker does not answer: %s",
	"base Uptime Kuma illisible : %w": "unreadable Uptime Kuma database: %w", "ignorée (type %s non géré) : %s\n": "skipped (type %s not supported): %s\n",
	"déjà présente : %s\n": "already present: %s\n", "ignorée (%v) : %s\n": "skipped (%v): %s\n", "sonde importée : %s (%s)\n": "monitor imported: %s (%s)\n",
	"%d sonde(s) importée(s)\n": "%d monitor(s) imported\n", "moyen d'alerte copié : %s (%s)\n": "alert channel copied: %s (%s)\n",
	"aucun moyen d'alerte repris": "no alert channel imported", "alertes désactivées : « vigie alertes on » pour les activer": "alerts disabled: “vigie alertes on” to enable them",
	"table des notifications illisible": "unreadable notification table", "notification illisible": "unreadable notification",
	"base Sun-Panel illisible : %w": "unreadable Sun-Panel database: %w", "carte importée : %s\n": "card imported: %s\n", "%d carte(s) importée(s)\n": "%d card(s) imported\n",
	"secret illisible : la clé de chiffrement a changé, saisis-le à nouveau": "unreadable secret: the encryption key changed, enter it again",
	"clé de chiffrement illisible : %s":                                      "unreadable encryption key: %s", "VIGIE_KEY est trop courte (%d caractères au moins)": "VIGIE_KEY is too short (at least %d characters)",
	"chiffrement de la base : %w": "database encryption: %w", "reprise des lignes masquées : %w": "migrating hidden lines: %w", "adresse directe invalide (adresse ou adresse:port)": "invalid direct address (address or address:port)", "adresse de la machine : %v": "machine address: %v", "Machine introuvable": "Machine not found", "La machine ne répond plus": "The machine no longer answers", "L'agent de cette machine n'envoie pas l'état des conteneurs : mets-le à jour et active Docker": "The agent of this machine does not send container states: update it and enable Docker", "compactage de la base impossible : %v": "cannot compact the database: %v",
	"%d secret(s) illisible(s) : remets la clé d'origine (VIGIE_KEY ou secret.key) ou saisis-les à nouveau": "%d unreadable secret(s): restore the original key (VIGIE_KEY or secret.key) or enter them again",
	"illisible : supprime-le et ajoute-le à nouveau":                                                        "unreadable: delete it and add it again",
	"certificat illisible : %w": "unreadable certificate: %w", "HTTPS arrêté : %v": "HTTPS stopped: %v", "HTTPS ouvert sur %s": "HTTPS open on %s",
	"empreinte SHA-256 du certificat auto-signé : %s":                "SHA-256 fingerprint of the self-signed certificate: %s",
	"relevé Docker indisponible : vérifie le conteneur vigie-docker": "Docker reading unavailable: check the vigie-docker container",
	"adresse d'image invalide (https://)":                            "invalid image address (https://)", "couleur invalide (#rrggbb)": "invalid colour (#rrggbb)",
	"identifiant Discord invalide (une suite de chiffres)": "invalid Discord identifier (digits only)", "mention inconnue": "unknown mention",
	"Discord refuse un nom contenant « discord » ou « clyde »": "Discord rejects a name containing “discord” or “clyde”",
	"la personnalisation n'existe que pour Discord":            "customisation is only available for Discord", "état inconnu": "unknown state",
	"Mon service": "My service",
	"Mise à jour": "Update", "Mise à jour disponible": "Update available", "Version %s disponible (installée : %s)": "Version %s is available (installed: %s)",
	"GitHub ne répond pas : %s": "GitHub does not answer: %s", "GitHub a répondu %d": "GitHub answered %d", "réponse de GitHub illisible": "unreadable answer from GitHub",
	"recherche de mise à jour : %v": "update check: %v", "aucune mise à jour à installer": "no update to install",
	"le service de mise à jour n'est pas actif": "the update service is not running", "une mise à jour est déjà en cours": "an update is already running",
	"installation automatique de la version %s": "installing version %s automatically",
	usage: usageEnglish,
}

const usageEnglish = `Usage:
  vigie serve                          run the application (default)
  vigie agent                          agent for another machine (VIGIE_TOKEN and VIGIE_SERVER or VIGIE_LISTEN)
  vigie agent-docker                   read containers for the agent (no network)
  vigie systeme liste                  list the other systems
  vigie systeme ajouter -nom N [-adresse http://IP:8096]   create a system and print its token
  vigie systeme supprimer -nom N
  vigie version                        print the version
  vigie passwd                         create the account or change the password
  vigie alertes on|off|test            enable, disable or test alerts
  vigie sonde liste                    list monitors
  vigie sonde ajouter -nom N -type T -cible C [-groupe G -intervalle 60 -essais 2 -reessai 60]
  vigie sonde supprimer -nom N
  vigie import-kuma <kuma.db>          import Uptime Kuma monitors
  vigie import-sunpanel <database.db>  import Sun-Panel cards
`
