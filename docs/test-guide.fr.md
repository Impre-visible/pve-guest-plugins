# Guide de test J1 et J2 (prototype Docker en lecture seule)

Ce guide se déroule entièrement dans un Proxmox VE imbriqué, une VM que vous
créez sur pve1. Sur pve1 lui-même, vous ne faites que créer cette VM et prendre
des snapshots : rien n'y est installé.

À la fin de J2, trois critères doivent être remplis :

1. un utilisateur PVEAuditor voit les conteneurs Docker du nœud, un
   utilisateur sans droits ne voit rien ;
2. si un point d'accroche de l'interface manque, le chargeur se désactive et
   l'interface d'origine fonctionne normalement ;
3. après désinstallation, `dpkg --verify pve-manager` ne signale rien.

La dernière section liste ce qu'il faut me renvoyer.

## J1. Créer le Proxmox VE imbriqué

### 1. Vérifier la virtualisation imbriquée sur pve1

Commande en lecture seule, sur pve1 :

```bash
cat /sys/module/kvm_intel/parameters/nested 2>/dev/null || cat /sys/module/kvm_amd/parameters/nested
```

`Y` ou `1` : c'est bon. Sinon, dites-le-moi avant d'aller plus loin. Pour ce
test, ce n'est pas bloquant : le nœud imbriqué n'aura à lancer que Docker et un
petit conteneur LXC, qui n'ont pas besoin de KVM.

### 2. Créer la VM

Téléversez l'ISO Proxmox VE de la même version que pve1 (9.2), puis créez la
VM avec ces réglages :

| réglage | valeur |
|---|---|
| Nom | `pve-test` (au choix) |
| Système | Linux 6.x, machine q35 |
| Processeur | type `host`, 2 à 4 cœurs |
| Mémoire | 6 Gio (8 si possible), ballooning désactivé |
| Disque | 64 Go, VirtIO SCSI single |
| Réseau | VirtIO sur `vmbr0`, pour joindre l'interface web depuis votre poste |

Installez Proxmox VE avec une adresse IP fixe sur votre réseau local. Dans la
suite, cette adresse est notée `IP_TEST`.

### 3. Dépôts et mises à jour

Dans l'interface du nœud imbriqué : Nœud, Updates, Repositories. Désactivez
les dépôts « enterprise » (PVE et Ceph), ajoutez « No-Subscription », puis en
console :

```bash
apt update && apt full-upgrade -y
```

Si la 9.3 est déjà publiée et que vous voulez rester en 9.2 pour coller à
pve1, faites seulement `apt update` ici : la mise à jour servira de test à
la vérification 5 de J2.

### 4. Snapshot

Sur pve1, VM arrêtée : snapshot nommé `propre`. Vous pourrez y revenir à tout
moment.

## J2. Préparer Docker sur le nœud imbriqué

Toutes les commandes suivantes se lancent en root dans le nœud imbriqué (SSH
ou console), jamais sur pve1.

### 1. Référence réseau avant Docker

Docker installé sur l'hôte modifie le pare-feu du noyau (la chaîne FORWARD),
ce qui peut couper le réseau des VM et conteneurs de Proxmox. C'est le point à
vérifier avant d'envisager Docker sur pve1.

Si le pare-feu Proxmox est actif sur pve1, activez-le aussi ici (Datacenter,
Firewall, Options) : c'est lui qui fait passer le trafic des ponts par
iptables (`net.bridge.bridge-nf-call-iptables=1`), sinon le test ne dirait rien
de pve1.

Créez un petit conteneur LXC Debian 13 sur `vmbr0` avec une adresse de votre
réseau, démarrez-le, puis notez le résultat de :

```bash
pct exec <CTID> -- ping -c 3 1.1.1.1
pct exec <CTID> -- getent hosts deb.debian.org
sysctl net.bridge.bridge-nf-call-iptables 2>/dev/null
iptables -S FORWARD | head -3
```

### 2. Installer Docker

Avec le dépôt officiel de Docker pour Debian :

```bash
apt install -y ca-certificates curl
install -m 0755 -d /etc/apt/keyrings
curl -fsSL https://download.docker.com/linux/debian/gpg -o /etc/apt/keyrings/docker.asc
chmod a+r /etc/apt/keyrings/docker.asc
cat >/etc/apt/sources.list.d/docker.sources <<EOF
Types: deb
URIs: https://download.docker.com/linux/debian
Suites: $(. /etc/os-release && echo "$VERSION_CODENAME")
Components: stable
Architectures: $(dpkg --print-architecture)
Signed-By: /etc/apt/keyrings/docker.asc
EOF
apt update
apt install -y docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin
docker version
```

### 3. Le réseau du conteneur LXC après Docker

Relancez les quatre commandes de l'étape 1. D'après la documentation de
Docker, quand il active lui-même le routage IP au démarrage, il règle aussi le
pare-feu pour rejeter le trafic transféré qui n'est pas explicitement accepté
(politique FORWARD à DROP). Si le ping ou la résolution DNS échouent
maintenant, c'est probablement la cause. La même documentation donne l'option
qui empêche ce réglage :

```bash
dockerd --help | grep ip-forward-no-drop     # l'option existe-t-elle dans cette version ?
echo '{ "ip-forward-no-drop": true }' >/etc/docker/daemon.json
systemctl restart docker
iptables -S FORWARD | head -1
```

Si la dernière commande affiche encore `-P FORWARD DROP`, la politique posée
au premier démarrage est restée en place : remettez-la avec
`iptables -P FORWARD ACCEPT`. Je suppose ici que Docker ne la rétablit pas
lui-même au redémarrage ; dites-moi ce que vous observez. Refaites ensuite le
test du conteneur.

Notez les résultats avant Docker, après Docker et après correctif : ils
décident de la marche à suivre pour pve1. Docker ne fonctionne qu'avec
`iptables-nft` ou `iptables-legacy` ; si pve1 utilise le pare-feu Proxmox en
mode nftables (option « nftables » du pare-feu de l'hôte), signalez-le-moi.

## J2. Installer pve-guest-plugins

### 1. Récupérer et construire

```bash
apt install -y git golang-go make
cd ~
git clone -b claude/j2-docker-read-only https://github.com/Impre-visible/pve-guest-plugins.git
cd pve-guest-plugins
make dist
```

### 2. Objets Docker de démonstration

```bash
test/demo/demo.sh up
docker ps -a
```

Vous devez voir `demo-web-1`, `demo-worker-1` et `solo-tty` démarrés,
`demo-oneshot-1` terminé et `created-only` jamais démarré.

### 3. Installer

```bash
dist/pve-guest-plugins-*/install.sh
```

Le script vérifie la version de Proxmox VE, installe les fichiers, démarre le
service `pve-guest-pluginsd` (port 8106) et, seulement si le service répond,
ajoute trois lignes balisées dans `/usr/share/pve-manager/index.html.tpl`. Il
garde une copie du fichier d'origine et sa somme SHA-256 dans
`/var/lib/pve-guest-plugins/`.

Ensuite, dans votre navigateur :

1. ouvrez `https://IP_TEST:8106/` et acceptez le certificat (c'est celui du
   port 8006 ; Firefox redemande pour chaque port, Chrome en général non) ;
   la page affiche « pve-guest-pluginsd ... is running » ;
2. rechargez l'interface Proxmox sans cache (Ctrl+Maj+R) et connectez-vous en
   root@pam.

## J2. Vérifications

Pour chaque ligne, notez OK ou ce que vous voyez à la place. La console du
navigateur (F12) est utile : la commande `PVEGuestPlugins` y affiche l'état du
chargeur.

### 1. L'arbre (root@pam)

| test | attendu |
|---|---|
| Vue serveur, nœud déplié | après les CT et VM : `demo` (stack), puis les conteneurs par ordre alphabétique |
| Icônes | icône de stack ou de conteneur, triangle vert si démarré, grisée si arrêté |
| Survol d'un conteneur | info-bulle « Status: running » ou équivalent |
| Vue par dossiers | groupes « Stacks Compose » et « Conteneurs Docker » (en anglais : « Compose stacks », « Docker containers ») |
| `PVEGuestPlugins.status` dans la console | `"active"` |

### 2. Le panneau d'un conteneur

Cliquez sur `demo-web-1`.

| onglet | attendu |
|---|---|
| Résumé | statut, durée de fonctionnement, image, ports, stack, CPU et mémoire qui se mettent à jour toutes les 5 s |
| Journaux | lignes horodatées, celles de stderr en rouge, `<b>not bold</b>` affiché tel quel (pas en gras) |
| Inspect | le JSON de `docker inspect` ; dans `Env`, seulement des noms suivis de `=<redacted>` |

Sur `demo-worker-1`, onglet Inspect : `DEMO_PASSWORD=<redacted>`, et la valeur
`s3cret-value` n'apparaît nulle part.

Sur la stack `demo` : Résumé avec « Conteneurs démarrés 2/3 », Journaux avec le
nom du service en tête de chaque ligne.

### 3. Les droits

```bash
pveum user add auditor@pve
pveum passwd auditor@pve
pveum acl modify / --users auditor@pve --roles PVEAuditor
pveum user add nobody@pve
pveum passwd nobody@pve
```

Connectez-vous avec chacun, dans une fenêtre de navigation privée (après y
avoir accepté le certificat du port 8106) :

| utilisateur | attendu |
|---|---|
| auditor@pve | voit les conteneurs et stacks ; onglets Résumé et Inspect, pas d'onglet Journaux (il faut VM.Console) |
| nobody@pve | voit le nœud (Proxmox liste toujours les nœuds) mais aucun objet Docker |

### 4. Échec fermé

a) Point d'accroche manquant. Dans la console du navigateur, en root :

```js
localStorage.setItem('pve-guest-plugins.break-hook', 'getTypeOrder')
```

Rechargez la page. Attendu : l'interface d'origine sans objets Docker, aucune
fenêtre d'erreur, dans la console l'avertissement
`[pve-guest-plugins] not enabled: missing or unexpected hooks: getTypeOrder - the stock UI is untouched.`,
et `PVEGuestPlugins.status` vaut `"off"`. Puis annulez et rechargez :

```js
localStorage.removeItem('pve-guest-plugins.break-hook')
```

b) Service arrêté :

```bash
systemctl stop pve-guest-pluginsd
```

Rechargez la page. Attendu : l'interface d'origine, sans fenêtre d'erreur ;
seule la console signale que `loader.js` n'a pas pu être chargé. Puis :

```bash
systemctl start pve-guest-pluginsd
```

### 5. Mise à jour de pve-manager

Une mise à jour remplace `index.html.tpl` et efface donc la ligne du
chargeur. Le crochet apt `/etc/apt/apt.conf.d/80pve-guest-plugins` la remet.

```bash
apt install --reinstall pve-manager      # ou apt full-upgrade si une mise à jour existe
pve-guest-plugins-ui status              # attendu : enabled
```

Rechargez l'interface : les objets Docker sont de retour. Si une nouvelle
version de l'interface a changé un point d'accroche, le chargeur se désactive
seul (comme au 4a).

### 6. Désinstallation

```bash
~/pve-guest-plugins/dist/pve-guest-plugins-*/uninstall.sh
dpkg --verify pve-manager
ss -ltn | grep 8106 || echo "port 8106 libre"
```

Attendu : le script dit « the template is byte-identical to the one before
installation », `dpkg --verify` n'affiche rien, le port 8106 est libre.
Rechargez l'interface : elle est d'origine.

### 7. Retour à l'état initial

Sur pve1 : restaurez le snapshot `propre` si vous voulez recommencer.

## Ce qu'il faut me renvoyer

1. La sortie de `install.sh` et celle de `uninstall.sh`.
2. Le tableau OK / pas OK des vérifications 1 à 6, avec une capture d'écran de
   l'arbre et une du panneau d'un conteneur.
3. Les résultats réseau du conteneur LXC : avant Docker, après Docker, après
   correctif.
4. En cas de problème : `journalctl -u pve-guest-pluginsd -n 100 --no-pager`
   et le contenu de la console du navigateur.

## Limites connues du prototype

- Lecture seule : ni démarrage, ni arrêt, ni console.
- Un seul nœud : chaque nœud ne montre que son propre Docker, et le
  navigateur ne parle qu'au service du nœud par lequel on se connecte. Un
  cluster demandera une agrégation, prévue plus tard.
- Le chargeur vise `https://<hôte>:8106/`. Derrière un proxy inverse qui ne
  publie que le port 443, il ne se charge pas (l'interface reste d'origine).
- La recherche globale en haut de l'interface ne trouve pas les objets Docker.
- `https://IP_TEST:8106/api/v1/types` est lisible sans connexion : il révèle
  la liste des plugins installés, rien de plus. Tout le reste exige un ticket
  Proxmox valide et les droits correspondants.
