# ACAR (serveur)

Le serveur auto-hébergé d'ACAR : il reçoit les **Segments** d'**Enregistrement** envoyés par les téléphones et les garde, pour que l'enregistrement survive à la perte du téléphone. Les termes sont en français ; le nom utilisé dans le code est indiqué entre parenthèses.

## Langage

**Hébergeur** (`Operator`) :
La personne qui fait tourner le serveur sur sa machine et en a la main (conteneur, volumes, base de données). Ce n'est pas un rôle de l'application : c'est une position hors d'elle.
_À éviter_ : administrateur, admin système, propriétaire

**Admin** (`RoleAdmin`) :
Le rôle d'un compte de l'interface web qui gère les comptes et les appareils et peut supprimer des enregistrements. Souvent tenu par l'**Hébergeur** au départ, mais un Admin peut n'avoir jamais touché à la machine.
_À éviter_ : administrateur (seul, ambigu avec l'Hébergeur), superutilisateur

**Compte** (`Account`) :
Une identité de l'interface web, désignée par un nom d'utilisateur et protégée par un mot de passe, qui porte un rôle (par exemple **Admin**). Un compte est une personne devant un navigateur, jamais un téléphone.
_À éviter_ : utilisateur (seul), login, profil

**Code d'installation** (`SetupCode`) :
Le code à usage unique que le serveur écrit dans ses journaux tant qu'aucun **Compte** n'existe ; le saisir permet de créer le premier **Admin**. Seul l'**Hébergeur**, qui lit les journaux, peut l'obtenir.
_À éviter_ : code d'activation, mot de passe initial

**Session** (`Session`) :
Le fait qu'un **Compte** soit connecté à l'interface web depuis un navigateur, de la connexion jusqu'à la déconnexion ou l'expiration.
_À éviter_ : session au sens d'un enregistrement (dire **Enregistrement**)

**Enregistrement** (`Recording`) :
Tout ce qu'un téléphone a capté entre l'appui sur « enregistrer » et l'arrêt. Il finit **terminé** (arrêté par l'utilisateur) ou **interrompu** (coupé net, constaté par le téléphone au lancement suivant).
_À éviter_ : session (réservé à la connexion web), capture, prise

**Segment** (`Segment`) :
Un court morceau d'un **Enregistrement**, numéroté à partir de 0 et lisible seul une fois déchiffré : l'unité que le téléphone envoie et dont le serveur accuse réception.
_À éviter_ : morceau, chunk, fragment, bloc

**Accusé de réception** (`Receipt`) :
La réponse par laquelle le serveur confirme qu'il garde un **Segment** et sait le déchiffrer, en renvoyant son hash ; le téléphone peut alors l'effacer. Il ne se donne qu'une fois le Segment écrit pour de bon.
_À éviter_ : ack (dans les textes), confirmation, reçu

**Appairage** (`Pairing`) :
Le lien établi entre un téléphone et le serveur quand le téléphone scanne le QR code affiché par un **Admin** ; il fait du téléphone un **Appareil**, autorisé à envoyer des **Segments** et la fin de ses **Enregistrements**, et rien d'autre.
_À éviter_ : connexion (réservé à la **Session**), lier, associer

**Appareil** (`Device`) :
Un téléphone appairé, tel que le serveur le connaît : un nom donné par l'**Admin** et un **Jeton d'envoi**. Il reste connu du serveur après sa **Révocation**.
_À éviter_ : téléphone (pour l'entité côté serveur), client, terminal

**Jeton d'envoi** (`UploadToken`) :
Le secret remis à un **Appareil** à l'**Appairage**, qui lui permet d'envoyer des **Segments** et la fin de ses **Enregistrements**, et rien d'autre : ni lister, ni lire, ni supprimer. Il n'expire pas ; seule la **Révocation** y met fin.
_À éviter_ : jeton d'accès, clé d'API, mot de passe de l'appareil

**Révocation** (`Revocation`) :
Le retrait définitif, décidé par un **Admin**, du droit d'un **Appareil** à envoyer des **Segments** et la fin de ses **Enregistrements**. Un Appareil révoqué ne se réactive pas : il faut un nouvel **Appairage**.
_À éviter_ : désactivation, blocage, suppression d'appareil
