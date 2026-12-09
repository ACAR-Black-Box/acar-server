# ACAR (serveur)

Le serveur auto-hébergé d'ACAR : il reçoit les morceaux d'enregistrement envoyés par les téléphones et les garde, pour que l'enregistrement survive à la perte du téléphone. Les termes sont en français ; le nom utilisé dans le code est indiqué entre parenthèses.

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
