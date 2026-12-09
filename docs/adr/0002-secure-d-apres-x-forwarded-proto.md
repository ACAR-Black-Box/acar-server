# `Secure` déduit de `X-Forwarded-Proto`, sans proxy de confiance déclaré

Le cookie de **Session** porte `Secure` quand la requête arrive en TLS direct ou porte `X-Forwarded-Proto: https`, quelle que soit sa provenance : l'Hébergeur n'a rien à déclarer. Faire confiance à cet en-tête sans vérifier qui l'envoie est sans danger ici : celui qui le falsifie sur une requête en HTTP simple reçoit un cookie `Secure` que son navigateur refuse, et ne gêne donc que lui-même. Nous avons écarté un réglage `ACAR_TRUSTED_PROXIES` obligatoire, qui aurait fait de chaque installation derrière un reverse proxy un piège de configuration pour un gain nul.

## Conséquences

- Ce raisonnement ne vaut que pour `X-Forwarded-Proto` et le drapeau `Secure`. L'IP du client (`X-Forwarded-For`) se falsifie, elle, au détriment des autres : rien ne s'en sert pour l'instant (le freinage des connexions se fait par nom d'utilisateur), et le jour où une fonction en a besoin (journal d'audit, limite par IP), il faudra un proxy de confiance déclaré.
- Pas de préfixe `__Host-` sur le cookie : il exige `Secure`, impossible en HTTP simple (ADR 0001).
