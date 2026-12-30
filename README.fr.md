# Vigie

**[English version](README.md)**

Une page d'accueil avec tes services, des sondes qui préviennent quand quelque chose tombe et les courbes de tes machines : un seul petit programme pour un serveur personnel. Un binaire Go d'environ 13 Mo, qui occupe environ 13 Mio de mémoire.

<p align="center">
  <a href="docs/home.fr.jpg"><img src="docs/home.fr.jpg" width="49%" alt="Page d'accueil : un bandeau pour la sonde en panne, trois machines et les cartes des services"></a>
  <a href="docs/usage.fr.jpg"><img src="docs/usage.fr.jpg" width="49%" alt="Page Consommation : mémoire, processeur et réseau de chaque conteneur et service"></a>
</p>

<p align="center"><sub>Captures d'une instance de test, avec des données inventées.</sub></p>

- **Accueil** : des cartes vers tes services, avec une adresse pour le réseau local et une pour l'accès à distance (VPN type Tailscale). Vigie choisit la bonne selon la façon dont tu ouvres la page.
- **Sondes** : HTTP, port TCP, ping et état d'un conteneur Docker, avec historique et disponibilité.
- **Systèmes** : processeur, mémoire, disque, réseau, température et batterie de ta machine, et d'autres machines grâce à un petit agent ; détail par conteneur.
- **Alertes** quand une sonde tombe, puis quand elle revient : Discord, Telegram, e-mail, ntfy ou webhook.
- Interface en anglais (par défaut) ou en français, base SQLite.

## Démarrage rapide

Sur Linux (PC, serveur ou Raspberry Pi, x86-64 ou ARM) avec [Docker](https://docs.docker.com/engine/install/) et Docker Compose :

    git clone https://github.com/SlynXe/Vigie.git vigie
    cd vigie
    sh install.sh

Le script affiche l'adresse à ouvrir et le **code d'installation** qui sert à créer ton compte. Sans le script : ajoute `VIGIE_LANG=fr` dans un fichier `.env`, lance `docker compose up -d --build`, puis `docker compose logs vigie` pour lire le code.

**Tu viens d'Uptime Kuma ?** Une fois Vigie lancée, importe une copie de sa base ([détails](#importer-depuis-uptime-kuma-ou-sun-panel)) :

    mkdir import
    cp /chemin/vers/kuma.db* import/
    sudo chown -R 1000:1000 import
    docker compose run --rm -v "$PWD/import:/import" vigie import-kuma /import/kuma.db

## Consommation

| Élément | Mémoire | Processeur (part d'un cœur) |
|---|---|---|
| Vigie | environ 13 Mio | environ 0,6 % |
| Lecteur Docker (facultatif) | environ 9 Mio | environ 0,2 % |
| Agent, sur une autre machine | environ 6 Mio | environ 0,2 % |
| Lecteur Docker de l'agent (facultatif) | environ 8 Mio | environ 0,1 % |

La mémoire est celle qu'occupent les conteneurs en marche (`docker stats`), mesurée avec la version 1.4.0 sur un serveur personnel x86-64 à 4 cœurs avec 13 sondes, 2 machines et 8 conteneurs ; l'agent a été mesuré sur un petit VPS x86-64. La part de processeur est une moyenne sur 4 minutes. Sur le disque : l'image Docker pèse environ 6 Mo à télécharger, le binaire environ 13 Mo, et le dossier des données devrait se stabiliser autour de 30 Mo pour une installation de cette taille (estimation, pas encore observée). Non mesuré sur un Raspberry Pi.

> **Projet personnel, fourni tel quel, sans garantie et sans support.** Il n'a pas été audité. Utilise-le à tes risques. L'installer, c'est accepter la [licence](LICENSE) et les [conditions d'utilisation](CONDITIONS.md). Lis les [notes de sécurité](#sécurité) avant de l'ouvrir au-delà de ton réseau.

## Installation

`install.sh` fait d'abord accepter la licence et les conditions, puis demande quoi installer (Vigie ou un agent), puis le port, s’il faut ajouter le HTTPS et si Vigie peut voir tes conteneurs. Il lance ensuite l'application, puis affiche son adresse et le code d'installation. Ouvre l'adresse dans ton navigateur, clique sur « Créer le compte », saisis ce code avec le nom d'utilisateur et le mot de passe de ton choix, puis accepte la licence et les conditions. Le code évite que le premier venu sur ton réseau s'approprie l'installation.

La première compilation prend quelques minutes sur une petite machine.

### Avec une image déjà construite

Chaque version publie une image Docker. Pour l’utiliser au lieu de construire, indique-la dans un fichier `.env`, puis relance `sh install.sh` :

    VIGIE_IMAGE=ghcr.io/slynxe/vigie:latest

### Sans Docker

Chaque version propose un binaire `vigie-linux-amd64`, `-arm64` ou `-arm`. Exemple de service systemd (`/etc/systemd/system/vigie.service`) :

    [Unit]
    Description=Vigie
    After=network-online.target

    [Service]
    ExecStart=/usr/local/bin/vigie serve
    Environment=VIGIE_DATA=/var/lib/vigie VIGIE_ADDR=:8095 VIGIE_LANG=fr
    StateDirectory=vigie
    DynamicUser=yes
    Restart=on-failure

    [Install]
    WantedBy=multi-user.target

Le ping peut alors demander `sysctl net.ipv4.ping_group_range="0 2147483647"`.

### Mettre à jour

    git pull
    sh install.sh

Le script repose ses questions à chaque fois : appuie sur Entrée pour garder la réponse précédente.

Tes données restent dans le volume `vigie-data`.

Mot de passe oublié ? `docker exec -it vigie /vigie passwd`

### Depuis le site

Quand une nouvelle version est publiée, Vigie affiche un bandeau à la personne connectée et envoie une seule alerte. **Réglages → Mises à jour** coupe la recherche (elle interroge GitHub deux fois par jour), et l'alerte a son propre bouton avec les autres règles.

Pour mettre à jour d'un clic, réponds oui à « Activer le bouton de mise à jour » dans `install.sh` (ce dossier doit venir de `git clone`). Un service à part, `vigie-updater`, reçoit alors le socket Docker et le droit d'écrire dans ce dossier, et ne fait qu'une chose : récupérer la version publiée, la reconstruire (ou télécharger l'image, qui doit être étiquetée `latest`) et relancer Vigie. Les agents des autres machines se mettent à jour séparément.

Quand le bouton est activé, **Réglages → Mises à jour** propose aussi **Installer automatiquement**, coupé par défaut : Vigie installe alors chaque version publiée sans rien demander, puis redémarre.

## Réglages

Une fois connecté, tout se règle dans l'interface :

- les cartes, leurs catégories et les sondes ;
- le titre, le nom de la machine et le fond d'écran ;
- ce qui apparaît sur l'accueil (titre, systèmes, catégories) ;
- les autres systèmes à surveiller ;
- les moyens d'alerte ;
- les conteneurs affichés ou masqués ;
- ton mot de passe.

## Surveiller sans charger la page

Une sonde HTTP charge la page, donc tes statistiques (et celles d'un CDN) la comptent. Pour l'éviter, utilise une sonde **Port TCP** ou **Ping** sur l'adresse du serveur lui-même : le formulaire propose un raccourci pour chaque machine où tourne Vigie ou son agent. Une telle sonde dit que le serveur répond, pas que chaque site fonctionne.

Une sonde **Conteneur Docker** peut surveiller un conteneur d'une autre machine : choisis la machine, puis le conteneur. Son agent doit être à jour et autorisé à lire Docker.

## Sites derrière Cloudflare

Une sonde HTTP peut recevoir une **adresse directe** (l'adresse VPN de ton serveur par exemple) : Vigie y va tout droit, en gardant le nom du site et en vérifiant le certificat, et Cloudflare ne la voit plus. Tes propres statistiques comptent toujours la page : fais ignorer l'agent `Vigie` par ton site, ou utilise une sonde TCP. Une telle sonde ne remarque plus une panne de Cloudflare ou du DNS.

## Au quotidien

- **Des noms au lieu des identifiants** : renomme n'importe quel conteneur avec le bouton ✎ dans Consommation. Les serveurs d'un panel Pterodactyl connecté sont nommés tout seuls.
- **Recherche** : un champ dans Consommation, et sur l'accueil à partir de six cartes. La touche `/` y mène.
- **Pause des alertes** pendant 1, 8 ou 24 heures pour une maintenance, dans les réglages des alertes. Les évènements restent au journal.

## Services hors Docker

Consommation liste aussi les services de la machine qui tournent hors Docker (une base ou un serveur web installés directement, par exemple), avec mémoire, processeur et une heure d'historique. Chaque ligne porte l'étiquette « service » ou « docker » et se renomme. **Masquer…** permet de cocher ce qu'on veut cacher sur la machine affichée (chaque machine a sa liste), et **Voir ce qui est caché** le fait revenir ; les réglages peuvent aussi couper tous les conteneurs ou tous les services. La plomberie du système est laissée de côté ; **Réglages → Conteneurs et services → Afficher aussi les services système** la fait revenir.

Vigie ne fait que lire les compteurs cgroup (`/sys/fs/cgroup`, monté en lecture seule) : elle ne peut rien démarrer ni arrêter. Le réseau n'est pas mesuré pour les services. Il faut cgroup v2, le réglage par défaut des distributions actuelles.

## Alertes

Dans les réglages, ajoute autant de moyens que tu veux ; chacun se teste d'un clic.

| Moyen | Ce qu'il faut |
|---|---|
| Discord | l'adresse d'un webhook du salon |
| Telegram | le jeton d'un bot (@BotFather) et l'identifiant de la discussion, après avoir écrit au bot |
| E-mail | un serveur SMTP, son port, les identifiants et les adresses |
| ntfy | un sujet, sur ntfy.sh ou ton propre serveur |
| Webhook | une adresse qui reçoit un JSON en POST |

Au-delà des sondes, Vigie peut prévenir (chaque règle s'active ou se coupe dans les réglages) : coupure de courant d'une machine portable, disque presque plein, température élevée, machine injoignable, certificat HTTPS bientôt expiré.

**Messages Discord.** Sur un salon Discord, **Personnaliser** change séparément le message de panne et celui de retour : titre, sous-titre, texte en plus, pied de message, barre de couleur, qui mentionner (@here, @everyone, un rôle ou un membre), image, lignes affichées, ainsi que le nom et la photo. Les textes acceptent `{name}`, `{state}`, `{reason}`, `{type}`, `{address}`, `{duration}`, `{host}` et `{date}`. Un aperçu suit ce que tu tapes, et **Envoyer un essai** l’envoie pour de vrai.

<img src="docs/discord.fr.png" width="384" alt="Messages Discord : une panne puis le retour en ligne">

<sub>Une panne et le retour en ligne, tels que reçus sur Discord ; l'adresse et la mention ont été remplacées.</sub>

**Qui reçoit quoi.** Par défaut, chaque alerte part vers les moyens marqués « Par défaut ». Dans **Réglages → Qui reçoit quoi**, choisis d'autres destinataires pour une sonde, une machine ou un serveur de jeu. Pour un moyen réservé à une seule chose, coupe son bouton « Par défaut ».

Les jetons et mots de passe sont enregistrés chiffrés dans la base (voir Sécurité) et ne sont jamais réaffichés.

## Serveurs de jeu (Pterodactyl)

Vigie peut afficher sur l'accueil les serveurs d'un panel [Pterodactyl](https://pterodactyl.io) : état, processeur, mémoire, disque, durée d'allumage et adresse.

1. Dans le panel, **Account → API Credentials**, crée une clé (elle commence par `ptlc_`). Une clé « Application » (`ptla_`) ne convient pas.
2. Dans Vigie, **Réglages → Pterodactyl → Ajouter un panel** : donne l'adresse du panel et la clé. Tu peux ajouter jusqu'à 10 panels.

Vigie peut prévenir quand un serveur qui tournait reste arrêté environ une minute, puis quand il revient (bouton « Serveur de jeu arrêté » dans les réglages des alertes).

> Une clé client a les mêmes droits que ton compte : console, fichiers, démarrage et arrêt. Vigie ne fait que lire et ne réaffiche jamais la clé, qu'elle enregistre chiffrée (voir Sécurité). Remplis **Allowed IPs** avec l'adresse de la machine de Vigie, ou utilise un compte invité avec peu de droits.

Dans Consommation et Système, les conteneurs des serveurs d’un panel connecté s’affichent sous le nom du serveur plutôt que sous leur identifiant.

Le panel est lu toutes les 30 secondes, jusqu'à 100 serveurs. Il lui faut un certificat HTTPS valide (ou du HTTP sur un réseau privé). Sans connexion, les adresses et les liens vers le panel sont masqués.

## Surveiller d'autres machines

**Vigie** s'installe sur une seule machine ; un **agent** sur chaque autre machine à afficher.

1. Dans Vigie, **Réglages → Systèmes → Ajouter un système** : un jeton s'affiche, une seule fois.
2. Sur la machine à surveiller, copie ce dossier, lance `sh install.sh` et choisis « Un agent ».
3. Réponds aux questions : comment les mesures arrivent, l'adresse, le jeton, et s'il faut suivre les conteneurs Docker.

Deux façons de faire arriver les mesures, à choisir de la même manière dans Vigie et dans le script :

- **La machine les envoie** (cas normal) : elle n'ouvre aucun port et envoie ses mesures toutes les 10 secondes. Fais-les passer par ton VPN ou en HTTPS : en HTTP sur internet, le jeton circulerait en clair.
- **Vigie vient les chercher** : pour une machine qui ne doit pas pouvoir joindre Vigie, un serveur public par exemple. L'agent écoute sur le port 8096, **uniquement** sur l'adresse privée ou de VPN indiquée : un port publié par Docker contourne le pare-feu. Vigie garde alors le jeton dans sa base.

> Suivre les conteneurs demande le socket Docker, qui donne le contrôle complet de la machine. Il n'est monté que dans un second conteneur **sans aucun réseau**, qui écrit un relevé que l'agent lit : l'agent joignable à distance n'a pas accès à Docker.

## Accès à Docker (facultatif)

Sans lui, Vigie fonctionne, mais sans les sondes « conteneur » ni la consommation par conteneur.

Sur Raspberry Pi OS, la mémoire des conteneurs peut rester à 0 tant que le cgroup mémoire n’est pas activé : ajoute `cgroup_enable=memory cgroup_memory=1` à la fin de la ligne de `/boot/firmware/cmdline.txt`, puis redémarre.

> **Avertissement.** `/var/run/docker.sock` donne un **contrôle complet de Docker**, donc en pratique de la machine entière. Il n'est monté que dans un second conteneur, `vigie-docker`, **sans aucun réseau**, qui ne fait que lire et écrire un relevé des conteneurs. Vigie elle-même ne touche jamais au socket.

1. Trouve le numéro du groupe `docker` : `getent group docker` (le troisième champ).
2. Écris-le dans un fichier `.env` à côté de `compose.yaml` : `DOCKER_GID=999` (avec ton numéro).
3. Relance avec le fichier complémentaire : `docker compose -f compose.yaml -f compose.docker.yaml up -d`.

## Sécurité

- **La lecture sans compte ne marche que depuis ton réseau** : le visiteur doit venir d'une adresse privée ou de VPN, et ouvrir Vigie par une adresse IP de ce type, un nom en un seul mot, ou un nom finissant par `.local`, `.lan`, `.home`, `.internal` ou `.ts.net`. Les autres voient l'écran de connexion. Si tu utilises ton propre nom de domaine et veux y voir le tableau de bord sans te connecter, mets `VIGIE_HOSTS=vigie.exemple.com` (séparés par des virgules ; `*` retire la protection).
- Derrière un mandataire inverse, fais-lui envoyer `X-Forwarded-For`, sinon Vigie ne voit que lui.
- Pour exiger un compte même chez toi, active « Demander une connexion pour voir » dans les réglages.
- **HTTPS** (facultatif) : `install.sh` le propose, ou ajoute `-f compose.https.yaml`. Vigie répond alors aussi sur le port 8444 (`VIGIE_HTTPS_PORT`) avec un certificat auto-signé, dont l'empreinte SHA-256 est écrite dans les journaux. Pour un certificat à toi, monte-le et renseigne `VIGIE_TLS_CERT` et `VIGIE_TLS_KEY` (redémarre après un renouvellement). Les agents refusent un certificat auto-signé : laisse-les en HTTP sur ton VPN.
- **N'expose pas le port HTTP sur internet** : publie le port HTTPS, ou place devant un mandataire inverse qui assure le HTTPS.
- Un port publié par Docker contourne généralement les règles `ufw`. Par défaut Vigie écoute sur toutes les adresses IPv4 ; mets `VIGIE_ADDRESS` dans `.env` pour la limiter à une seule (celle de ton VPN par exemple). `VIGIE_ADDRESS=[::]` ajoute l'IPv6, souvent joignable depuis internet.
- Pour signaler une faille ou changer la clé de chiffrement, voir [SECURITY.md](SECURITY.md#en-français). Modifier seulement `VIGIE_KEY` ne suffit pas : les secrets enregistrés deviendraient illisibles.
- Les essais de connexion sont limités par adresse, plus sévèrement pour les adresses venues d'internet.
- Les jetons d'alerte, webhooks, clés de panel et jetons d'agent sont chiffrés dans la base (AES-256-GCM). La clé est `VIGIE_KEY`, écrite par `install.sh` dans `.env` ; sans elle, Vigie crée `secret.key` à côté de la base. Le chiffrement protège une copie de la base seule, pas contre quelqu'un qui peut lire les deux, ou qui contrôle la machine.

## Importer depuis Uptime Kuma ou Sun-Panel

Les commandes pour Uptime Kuma sont dans le [démarrage rapide](#démarrage-rapide). Travaille sur une **copie** de la base (l'original n'est jamais modifié), prise de préférence outil arrêté. Pour Sun-Panel, même principe avec `database.db` et la commande `import-sunpanel`.

D'Uptime Kuma, Vigie reprend les sondes HTTP, port, ping et Docker avec leurs groupes, et les alertes Discord, Telegram et webhook. Les sondes « mot-clé » et « requête JSON » deviennent de simples sondes HTTP, qui ne vérifient plus le contenu ; les autres types sont ignorés, et listés. Si tu n'avais encore aucun moyen d'alerte, les alertes restent coupées après l'import pour éviter les doublons : réactive-les dans les réglages. Supprime ensuite le dossier `import`, qui contient des données sensibles.

## Ligne de commande

Les noms des commandes sont en français, même quand l'interface est en anglais : `sonde`, `alertes`, `systeme` (une machine) ; `liste`, `ajouter`, `supprimer`.

    docker exec vigie /vigie sonde liste
    docker exec vigie /vigie alertes off
    docker exec vigie /vigie alertes test
    docker exec vigie /vigie help

`alertes off` coupe toutes les alertes et `alertes on` les rétablit. `docker exec -it vigie /vigie passwd` redéfinit un mot de passe oublié.

Variables d'environnement : `VIGIE_KEY` (clé de chiffrement), `VIGIE_HTTPS_ADDR`, `VIGIE_TLS_CERT`, `VIGIE_TLS_KEY`, `TZ` (fuseau horaire), `VIGIE_LANG` (`en` ou `fr`), `VIGIE_HOSTNAME` (nom de la machine tant que rien n'est saisi dans les réglages), `VIGIE_ADDR` (port d'écoute), `VIGIE_DATA` (dossier des données).

Les données sont dans le volume Docker `vigie-data`. Sauvegarde-le, avec le fichier `.env` : sans sa `VIGIE_KEY`, il faudra ressaisir les moyens d'alerte, les panels et les jetons d'agent.

## Historique

Détaillé sur 7 jours, puis en moyennes horaires sur 90 jours. Les pannes sont gardées un an.

## Développement

    docker run --rm -v "$PWD":/src -w /src -e CGO_ENABLED=0 golang:1.26-alpine go test ./...

## Licence

[MIT](LICENSE) © 2026 SlynXe.
