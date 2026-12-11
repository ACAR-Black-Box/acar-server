# ACAR (serveur)

Le serveur auto-hébergé d'ACAR : il reçoit les **Segments** d'**Enregistrement** envoyés par les téléphones et les garde, pour que l'enregistrement survive à la perte du téléphone. Les termes sont en français ; le nom utilisé dans le code est indiqué entre parenthèses.

## Langage

**Hébergeur** (`Operator`) :
La personne qui fait tourner le serveur sur sa machine et en a la main (conteneur, volumes, base de données). Ce n'est pas un rôle de l'application : c'est une position hors d'elle.
_À éviter_ : administrateur, admin système, propriétaire

**Admin** (`RoleAdmin`) :
Le rôle d'un compte de l'interface web qui gère les comptes et les appareils, supprime et restaure des enregistrements et consulte le **Journal d'audit**. Souvent tenu par l'**Hébergeur** au départ, mais un Admin peut n'avoir jamais touché à la machine.
_À éviter_ : administrateur (seul, ambigu avec l'Hébergeur), superutilisateur

**Lecteur** (`RoleReader`) :
Le rôle d'un **Compte** qui peut lister, consulter et télécharger tous les **Enregistrements**, de tous les **Appareils**, sans rien supprimer ni gérer : ni comptes, ni appareils, ni **Journal d'audit**.
_À éviter_ : invité, spectateur, utilisateur (seul)

**Compte** (`Account`) :
Une identité de l'interface web, désignée par un nom d'utilisateur et protégée par un mot de passe, qui porte un rôle : **Admin** ou **Lecteur**. Un compte est une personne devant un navigateur, jamais un téléphone.
_À éviter_ : utilisateur (seul), login, profil

**Invitation** (`Invitation`) :
Le lien à usage unique, valable 7 jours, qu'un **Admin** crée pour un rôle donné, avec une mention qui dit pour qui, et transmet lui-même : la personne qui l'ouvre choisit son nom d'utilisateur et son mot de passe, ce qui crée son **Compte**. Elle ne vaut que tant que son créateur est Admin.
_À éviter_ : code d'invitation, parrainage, inscription

**Réinitialisation** (`PasswordReset`) :
Le lien à usage unique, valable 7 jours, qu'un **Admin** crée pour un **Compte** existant afin qu'il choisisse un nouveau mot de passe ; dès sa création, l'ancien ne marche plus et les **Sessions** du Compte sont fermées.
_À éviter_ : mot de passe oublié, récupération

**Fermeture** (`Closure`) :
La fin définitive d'un **Compte**, décidée par un **Admin** : il ne peut plus se connecter et son nom redevient libre, mais ce qu'il a fait reste lisible au **Journal d'audit**.
_À éviter_ : suppression (réservée aux **Enregistrements**), désactivation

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

**Segment manquant** (`MissingSegment`) :
Un numéro de **Segment** que le serveur n'a pas reçu alors qu'il est inférieur au nombre annoncé par la fin de l'**Enregistrement**, ou au plus haut numéro déjà reçu. Il peut encore arriver : le téléphone ne l'efface qu'après l'**Accusé de réception**.
_À éviter_ : segment perdu, trou (seul), segment absent

**Segment altéré** (`AlteredSegment`) :
Un **Segment** reçu dont le fichier gardé ne correspond plus au hash de son **Accusé de réception**, ou ne peut plus être lu. Il a été reçu : il ne fait pas d'un **Enregistrement** un Enregistrement **incomplet**, mais il est illisible.
_À éviter_ : segment corrompu, segment manquant (pour celui-ci)

**État de réception** (`ReceptionStatus`) :
Ce que le serveur détient d'un **Enregistrement** : **en cours** (aucune fin reçue), **complet** (fin reçue et aucun **Segment manquant**) ou **incomplet** (fin reçue, des Segments manquent). Il est distinct de la fin **terminé** / **interrompu**, qui dit ce qui s'est passé sur le téléphone.
_À éviter_ : statut (seul), état de l'enregistrement, terminé (pour « complet »)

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

**Consultation** (`View`) :
L'ouverture par un **Compte** de la page de lecture d'un **Enregistrement**, telle que le **Journal d'audit** la retient : une par ouverture, quelle que soit la durée regardée ensuite.
_À éviter_ : lecture (pour l'acte tracé), visionnage

**Téléchargement** (`Download`) :
La copie d'un **Enregistrement** en un seul fichier vidéo (ou audio) remise au navigateur d'un **Compte**, avec ce que le serveur en détient à cet instant ; les **Segments manquants** et **altérés** y restent des trous, à leur place dans le temps.
_À éviter_ : export, extraction

**Suppression** (`Deletion`) :
Le geste par lequel un **Admin** met un **Enregistrement** à la **Corbeille** : il disparaît pour tous les Comptes, mais reste restaurable jusqu'à son **Effacement**.
_À éviter_ : effacement (pour ce geste), purge

**Corbeille** (`Trash`) :
Là où un **Enregistrement** supprimé attend son **Effacement** pendant 7 jours. Seul un **Admin** l'y voit et peut l'en sortir ; personne ne peut avancer l'Effacement depuis l'interface. Les **Segments** qui arrivent pour lui entre-temps sont encore gardés.
_À éviter_ : archive, enregistrements supprimés

**Restauration** (`Restoration`) :
Le retour, décidé par un **Admin**, d'un **Enregistrement** de la **Corbeille** dans la liste, avec tous ses **Segments**, y compris ceux reçus pendant qu'il y était.
_À éviter_ : récupération, annulation de la suppression

**Effacement** (`Purge`) :
La disparition définitive, au terme de la **Corbeille**, des **Segments** d'un **Enregistrement** et de tout ce que le serveur en savait, sauf son identifiant : il refuse ensuite tout envoi pour cet Enregistrement, qui ne peut donc pas renaître.
_À éviter_ : suppression définitive, purge (dans les textes)

**Journal d'audit** (`AuditLog`) :
La liste, en ajout seul, de qui a fait quoi dans l'interface web : **Consultations**, **Téléchargements**, **Suppressions**, **Restaurations**, **Effacements**, et la gestion des **Comptes** et des **Appareils**. Seuls les **Admins** la consultent ; elle tient contre l'application, pas contre l'**Hébergeur**.
_À éviter_ : journaux, logs (réservés aux journaux du conteneur), historique
