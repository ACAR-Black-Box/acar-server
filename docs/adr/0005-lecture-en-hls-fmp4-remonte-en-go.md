# Lecture en HLS, chaque Segment remonté en MP4 fragmenté par le serveur

L'interface web lit un Enregistrement en HLS : le serveur publie une playlist, et chaque Segment, déchiffré en mémoire à la demande (ADR 0004), est réécrit en Go en fragment MP4 (son `moov` devient `moof`/`mdat`) et précédé d'un segment d'initialisation commun. La playlist suit la réception : ouverte tant que la fin n'est pas reçue, ce qui permet de suivre un Enregistrement en quasi-direct, et close ensuite. Les Segments manquants y sont marqués comme des trous, pas sautés en silence. Le navigateur lit cette playlist avec hls.js, fourni dans les fichiers statiques du serveur et jamais chargé depuis un CDN, pour que l'interface marche derrière un tunnel sans accès à Internet ; la lecture HLS native du navigateur ne sert qu'à défaut, là où hls.js ne tourne pas (iOS avant 17.1).

## Options écartées

- **Enchaîner les MP4 des Segments en changeant le `src` du lecteur** : simple, mais une saccade toutes les ~2 s.
- **Recoller l'Enregistrement en un seul MP4 progressif** : lisible partout, mais pas de quasi-direct (il faut recharger) et les trous sont mal représentés.
- **Lecture native d'abord, hls.js à défaut** : la lecture native ne laisse pas sauter un fragment altéré (elle s'arrête sur l'erreur) ni repérer le bord du direct ; Chrome la propose désormais lui aussi, et elle y prendrait la place de hls.js.
- **Remonter avec ffmpeg** : l'image est distroless et le binaire statique, sans CGO ; embarquer ffmpeg alourdirait l'image et la chaîne de construction pour une réécriture de conteneur que Go fait seul.

## Conséquences

- Aucun fichier en clair n'est écrit : chaque requête de fragment déchiffre un Segment, vérifie son SHA-256 contre celui de l'Accusé de réception, et le remonte en mémoire. Un écart fait du Segment un trou marqué **altéré**.
- HLS interdit de réécrire un passage déjà publié de la playlist : un Segment manquant qui arrive pendant la lecture n'apparaît qu'en rechargeant le lecteur ; seuls les Segments qui suivent le dernier reçu s'ajoutent en direct.
- La ligne de temps enchaîne les Segments consécutifs par leurs propres durées ; seule la longueur d'un trou dépend de l'horloge du téléphone.
- hls.js est une dépendance JavaScript vendue dans le dépôt : sa mise à jour est manuelle.
