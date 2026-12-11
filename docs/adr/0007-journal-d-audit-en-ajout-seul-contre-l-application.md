# Journal d'audit en ajout seul contre l'application, pas contre l'Hébergeur

Le Journal d'audit est une table de la base que des triggers empêchent de modifier ou d'effacer, et qu'aucun code ne purge : rien dans l'interface, pas même un Admin, ne peut réécrire ce qui y est inscrit. Il ne se défend pas contre l'Hébergeur, qui a la main sur la base et pourrait tout réécrire, triggers compris. Nous avons écarté un chaînage des entrées par hash : il ne révélerait une réécriture que si la tête de la chaîne était gardée hors du serveur, ce que rien ne prévoit. Comme pour la clé (ADR 0003), la confiance repose sur la machine de l'Hébergeur.

## Conséquences

- Une entrée copie le nom d'utilisateur du Compte et ce qui désigne sa cible (date de début et nom de l'Appareil d'un Enregistrement), pour rester lisible après une Suppression, un Effacement ou la fin d'un Compte.
- Pas d'adresse IP : sans proxy de confiance déclaré, elle se falsifie au détriment des autres (ADR 0002).
- Le journal grandit sans fin. Le jour où il faudra le réduire, cette décision devra être revue.
