# ACAR (serveur)

Le serveur auto-hébergé d'ACAR : il reçoit les morceaux d'enregistrement envoyés par les téléphones et les garde, pour que l'enregistrement survive à la perte du téléphone. Les termes sont en français ; le nom utilisé dans le code est indiqué entre parenthèses.

## Langage

**Hébergeur** (`Operator`) :
La personne qui fait tourner le serveur sur sa machine et en a la main (conteneur, volumes, base de données). Ce n'est pas un rôle de l'application : c'est une position hors d'elle.
_À éviter_ : administrateur, admin système, propriétaire

**Admin** (`RoleAdmin`) :
Le rôle d'un compte de l'interface web qui gère les comptes et les appareils et peut supprimer des enregistrements. Souvent tenu par l'**Hébergeur** au départ, mais un Admin peut n'avoir jamais touché à la machine.
_À éviter_ : administrateur (seul, ambigu avec l'Hébergeur), superutilisateur
