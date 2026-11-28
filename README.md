# TorrentLinker-NG

Remet en partage les fichiers que vous avez déjà, sans les retélécharger ni les toucher : TorrentLinker-NG compare votre bibliothèque aux torrents de vos indexeurs Torznab (tracker natif, Prowlarr, Jackett), ajoute les correspondances à votre client torrent, fait vérifier les données par le client à 100 %, puis lance le partage. Il fait aussi du **cross-seed** entre indexeurs.

Réécriture en **Go** du cœur de [TorrentLinker](https://git.mma.dev/Vietnoirien/TorrentLinker) :

- **Tout tourne sur le serveur.** Scans, recherches, injections et vérifications sont des tâches de fond. La page web n'affiche que l'état : vous pouvez la fermer, l'indexation continue. Dans l'original, la vérification et les scans automatiques étaient lancés par des minuteurs JavaScript du navigateur.
- **Un binaire statique d'environ 12 Mo** dans une image Alpine avec MediaInfo (pour les `.nfo` d'upload), sans Python ni ffmpeg. L'image tourne en utilisateur non-root, avec un système de fichiers en lecture seule et aucune capacité.
- **SQLite** (WAL) pour l'état, qui survit aux redémarrages. Les recherches interrompues reprennent toutes seules.

## Fonctionnalités

| | |
|---|---|
| **Bibliothèque** | Dossiers par type (films, séries, musique, livres, jeux, 3D, autre), découpage par profondeur ou **automatique** (films, packs de saison *et* leurs épisodes, disques BDMV/VIDEO_TS). Rescans incrémentaux : un dossier dont aucun répertoire n'a changé n'est pas relu. |
| **État de partage** | Chaque élément est *orphelin*, *partiellement partagé* ou *en partage*, **par indexeur**. Les domaines d'annonce de chaque tracker sont appris automatiquement. |
| **Recherche** | Un worker par indexeur, au rythme choisi : intervalle, plafond horaire, respect de `Retry-After` et des 429. Recherche par identifiant IMDb/TMDb (nom du dossier ou `.nfo`), puis par titre, année, saison et épisode. Pré-filtrage sur la taille avant tout téléchargement de `.torrent`. Les `.torrent` sont mis en cache, pour ne jamais être retéléchargés. |
| **Correspondance** | Par tailles de fichiers, les noms et les dossiers ne servant qu'à départager. Correspondances complètes ou **partielles** (pack incomplet), fichiers ignorés configurables (`.nfo`, samples…). |
| **Sécurité des données** | Vérification locale de pièces SHA-1 *avant* d'ajouter quoi que ce soit au client (échantillon ou totalité). La vérification du client doit ensuite atteindre 100 %. Un échec retire le torrent, jamais les données, et le candidat est rejeté pour de bon. Vos fichiers ne sont jamais renommés sur le disque. |
| **Dispositions** | Mêmes chemins, **renommage dans le client** (qBittorrent, Deluge) ou **dossier de liens** symboliques ou physiques (Transmission, partiels). |
| **Cross-seed** | Une donnée partagée sur un tracker est cherchée sur les autres. Les torrents complets du client hors bibliothèque peuvent aussi servir de source. |
| **Clients** | qBittorrent 4.1+ et 5.x, Transmission 3+ et Deluge 2 (interface web). Plusieurs clients possibles, avec **correspondance de chemins** pour les clients dans un autre conteneur. |
| **Interface web** | Tableau de bord temps réel, bibliothèque filtrable, file de validation, vue torrents combinée (groupée par tracker, catégorie, client ou état), recherche manuelle avec envoi au client, réglages. En français, thème clair et sombre, utilisable sur mobile. |
| **Upload C411** | Pour tout élément qu'aucun torrent de C411 ne couvre : nom de release conforme, `.nfo`, description BBCode, options de catégorie, règles vérifiées et releases similaires signalées. Les 8 catégories sont couvertes : films et séries, audio, ebooks, applications, jeux, émulation, GPS, impression 3D. À l'envoi, le torrent est créé, un **brouillon** est enregistré sur C411 et le torrent est mis en partage. |
| **Import** | Indexeurs depuis Prowlarr ou Jackett, en un clic. |

### Hors périmètre (non portés)

Le lecteur multimédia, l'assistant IA et les agents MCP, la planification « Zen », les comptes membres et le site communautaire ne sont pas repris. Les clients rTorrent et µTorrent non plus. Cette version se concentre sur la réconciliation bibliothèque ↔ tracker, qui est le cœur de l'outil.

## Démarrage avec Docker

```bash
git clone <ce dépôt> torrentlinker-ng && cd torrentlinker-ng
echo 'un-mot-de-passe-solide' > deploy/web-password.txt
TL_DATA=/srv/data docker compose up -d --build
```

Ouvrez ensuite <http://127.0.0.1:8787> et configurez dans l'ordre : **Réglages → Clients torrent**, puis **Indexeurs**, puis **Bibliothèque**. Le premier scan démarre aussitôt.

> **Le point clé : les chemins.** Montez vos données dans TorrentLinker **au même chemin** que dans le conteneur du client (par exemple `/srv/data:/data` dans les deux). Sinon, ajoutez une *correspondance de chemins* au client : le bouton « Tester la connexion » liste les dossiers du client introuvables côté TorrentLinker.

L'image tourne sous l'UID:GID donné par `user:` (1000:1000 par défaut). Prenez le même que le propriétaire de vos fichiers. Pour la configuration, montez un volume en écriture sur `/config` : il contient la base SQLite et les `.torrent`, en mode 0600.

### Variables d'environnement

| Variable | Défaut | Rôle |
|---|---|---|
| `TL_WEB_PASSWORD` / `TL_WEB_PASSWORD_FILE` | — | Mot de passe de l'interface (le fichier est recommandé, via un secret Docker). |
| `TL_WEB_PASSWORD_HASH` | — | Variante hachée : `docker run --rm torrentlinker-ng hash-password 'secret'`. |
| *(aucune des trois)* | | L'interface demande de créer le mot de passe à la première visite. |
| `TL_AUTH=none` | — | Désactive l'authentification (seulement derrière un proxy qui authentifie). |
| `TL_SECURE_COOKIE=1` | `0` | Cookie de session `Secure`, derrière HTTPS. |
| `TL_ROOT_PATH` | — | Sous-chemin derrière un proxy (ex. `/torrentlinker`). |
| `TL_CONFIG_DIR` | `/config` | Dossier de la base et des `.torrent`. |
| `TL_WEB_PORT` / `TL_LISTEN` | `8787` | Port ou adresse d'écoute. |
| `TL_LOG_LEVEL=debug` | `info` | Journaux détaillés. |
| `TL_BACKUP_KEEP` | `7` | Nombre de sauvegardes quotidiennes de la base gardées dans `/config/backups` (`0` désactive). |

### Sauvegardes et intégrité

Au démarrage, TorrentLinker vérifie la base (`PRAGMA quick_check`) et refuse de démarrer si elle est endommagée, plutôt que d'y écrire. Une fois par jour, il en écrit une copie cohérente dans `/config/backups` (`VACUUM INTO`, sans arrêt du service). Une base qui échoue à la vérification n'est jamais sauvegardée : les bonnes copies restent dans la rotation.

Pour restaurer : arrêtez le conteneur, supprimez `torrentlinker.db`, `torrentlinker.db-wal` et `torrentlinker.db-shm`, copiez la sauvegarde voulue en `torrentlinker.db`, puis relancez. Pour une copie hors machine, sauvegardez `/config/backups` plutôt que la base vivante.

## Fonctionnement

```
scan (toutes les 6 h + à la demande)  ─┐
lecture des clients (toutes les 2 min) ─┼─► couverture par indexeur ─► file de recherches
                                        │
worker par indexeur (rythme propre) ────┴─► candidats ─► filtre taille ─► .torrent ─► correspondance
                                                                                         │
                       ┌─ vérification locale (pièces SHA-1) ◄──────────────────────────┘
                       ▼
     ajout en pause ─► renommage / liens ─► fichiers absents exclus ─► vérification du client
                                                                              │
                          100 % : démarrage │ partiel : vérifié, laissé en pause │ échec : retrait + rejet
```

- **Correspondance complète** (tous les fichiers utiles présents) : injectée automatiquement si l'option est active, sinon elle attend votre validation.
- **Correspondance partielle** (activez « Chercher des correspondances partielles ») : toujours vérifiée localement en entier, puis laissée en pause. Les fichiers manquants restent exclus.
- **Données illisibles ici** (par exemple un torrent du client stocké sur un disque non monté) : jamais injecté automatiquement, il attend votre validation.
- Un élément déjà partagé sur un indexeur n'y est plus cherché. Il est recherché à nouveau tous les *N* jours (14 par défaut) ou à la demande, éventuellement avec une requête personnalisée.

## Upload vers C411

Activez-le dans **Réglages → Upload C411**. Il vous faut :

- l'indexeur qui représente C411 (« introuvable » veut dire : cherché sur cet indexeur, sans aucune correspondance) ;
- votre **adresse d'annonce** personnelle, qui contient votre passkey ;
- une **clé API C411 avec le droit `drafts:rw`** ;
- en option, une clé TMDb : titre français, synopsis et affiche pour la vidéo.

Les secrets ne sont jamais renvoyés à l'interface.

Pour chaque élément introuvable, la préparation se fait en arrière-plan.

**Ce qui est préparé :**
- **Nom de la release** selon le modèle de la catégorie, par exemple `Titre.Année.MULTI.VFF.1080p.BluRay.EAC3.5.1.x264-TEAM`, `Artiste.Album.Année.FLAC.16bit.44.1kHz-TAG`, `Titre.Auteur.FRENCH.EPUB-TAG`, `Nom Version [OS FR Type]` ou `Nom.Source.[PACK].STL`. La langue, la résolution, la source, le HDR, l'audio et le codec sont lus par **MediaInfo**. La team d'origine est conservée, sinon le nom finit par `NOTAG`.
- **Fichiers du torrent** sous le nom de la release. Vos fichiers ne sont jamais renommés : le client les relie par renommage interne ou par liens.
- **`.nfo`**, sur le modèle de C411NFO : sortie MediaInfo complète pour la vidéo, liste des pistes pour l'audio, liste de fichiers sinon.
- **Description BBCode** et **options de catégorie**, préremplies depuis l'API C411.

**Ce qui est contrôlé :**
- **Règles bloquantes :** archives, conteneurs refusés, teams bannies, encodage GPU, débit minimal, absence de français, packs hétérogènes, débits audio, formats ebook, trainers et installeurs qui téléchargent, `.bin` sans `.cue`…
- **Points à vérifier par vous :** titre français, sources interdites, plateforme VOD, saison incomplète, slots, type de release…
- **Releases similaires déjà sur C411**, par recherche du titre ou de l'identifiant TMDb.

L'envoi se fait depuis la page **Uploads C411**, après relecture :

1. Création du torrent : privé, `source=C411` (le hash ne change donc pas à la publication), taille de pièce du barème C411.
2. Enregistrement d'un **brouillon** sur C411 (`POST /api/user/drafts`).
3. Mise en partage immédiate depuis vos fichiers, avec vérification à 100 %.

La **publication reste manuelle**, sur C411 : relisez le brouillon et ajoutez l'image.

L'option « Envoyer automatiquement les brouillons » (désactivée par défaut) n'envoie que les uploads sans règle bloquante, sans release similaire et avec toutes les options obligatoires. Les points à vérifier ne sont alors relus par personne.

> La forme exacte de quelques champs de l'API C411 (`tmdbData`, réponse de `by-tmdb`) est reprise de l'original, qui les signalait lui-même comme non confirmés. Contrôlez votre premier brouillon sur le site.

## Développement

```bash
go test ./...                    # tests unitaires
go run ./cmd/torrentlinker       # TL_CONFIG_DIR=./dev pour une base locale
go run ./tools/fakeindexer       # indexeur Torznab + API C411 de démonstration, bibliothèque d'exemple
```

Tests d'intégration contre de vrais clients (scénario complet : scan, recherche, renommage ou liens, vérification, partage, rejet des fausses correspondances, partiel) :

```bash
TL_IT_QBIT=http://127.0.0.1:8080 TL_IT_TRANSMISSION=http://127.0.0.1:9091 \
TL_IT_DELUGE=http://127.0.0.1:8112 TL_IT_DATA=/tmp/it \
go test -tags integration ./internal/client/ ./internal/engine/
```

Les tests d'upload (`internal/upload`) utilisent `ffmpeg` et `mediainfo` s'ils sont installés.

Arborescence : `internal/upload` (profils C411, API, TMDb), `internal/mediainfo`, `internal/meta` (bencode, pièces, création de torrents), `internal/match` (correspondance), `internal/library` (scan), `internal/release` (noms de releases), `internal/torznab` (indexeurs), `internal/client` (qBittorrent, Transmission, Deluge), `internal/store` (SQLite), `internal/engine` (tâches de fond), `internal/web` (API et interface intégrée).

`go.mod` récupère `golang.org/x/sys` et `golang.org/x/text` depuis leurs miroirs GitHub officiels : même code, compilable même sans `proxy.golang.org`.
