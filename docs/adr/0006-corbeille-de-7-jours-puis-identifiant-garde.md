# Suppression en Corbeille de 7 jours, puis identifiant gardé pour toujours

Supprimer un Enregistrement le met à la Corbeille : il disparaît pour tous, un Admin peut le restaurer pendant 7 jours, puis le serveur l'efface. Aucun bouton ne vide la Corbeille plus tôt : ACAR existe pour que la preuve survive, et la menace qui reste après le vol du téléphone est un Compte Admin compromis, contraint ou une fausse manœuvre, que ces 7 jours rattrapent. Le manque de place ne justifie pas d'exception dans l'interface : l'Hébergeur a la main sur la machine. Après l'Effacement, le serveur garde l'identifiant de l'Enregistrement et répond `410 Gone` (`recording_deleted`) à tout envoi pour lui, Segment ou fin : sans cela, un téléphone qui renvoie un Segment pas encore acquitté le ferait renaître. L'app traite cette réponse comme « le serveur n'en veut plus » et cesse d'envoyer cet Enregistrement ; le sort de ses copies se décide côté app (acar-app#26).

## Options écartées

- **Suppression immédiate** : libère la place tout de suite, mais une seule action d'un Compte compromis détruit une preuve pour de bon.
- **Corbeille vidable par un Admin** : rend le délai inutile contre un Compte compromis.
- **Refuser de supprimer un Enregistrement en cours** : celui d'un téléphone perdu ne reçoit jamais sa fin et resterait indélébile.

## Conséquences

- La Suppression est permise quel que soit l'État de réception. Pendant la Corbeille, les Segments qui arrivent sont gardés et acquittés comme avant, pour qu'une Restauration rende l'Enregistrement entier ; le `410` ne vient qu'après l'Effacement.
- Une suppression ne libère la place qu'au bout de 7 jours : la garde des 100 Mo libres peut refuser des Segments pendant ce temps.
- La réponse `410 recording_deleted` fait partie du contrat avec l'app et ne doit plus changer de sens.
