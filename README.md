# iPhone-werkpaard

Laat een iPhone taal- en beeldmodellen draaien en bedien hem vanaf een Windows-laptop, via de kabel.

- `telefoon/` is de app voor de iPhone. Tekst en code draaien op de GPU (llama.cpp), afbeeldingen op de Neural Engine (Core ML).
- `laptop/` is het programma voor Windows: modellen beheren, chatten, code, beeld en afstellen.
- `.github/workflows/bouwen.yml` bouwt allebei bij elke wijziging. De resultaten staan onder Actions, bij Artifacts:
  `laptop-programma` (het exe-bestand) en `iphone-app` (de ipa).

De app luistert alleen op de telefoon zelf, dus hij is via de kabel bereikbaar en niet via wifi.
Hij is gebouwd voor chips vanaf de A15 (iPhone 13) en iOS 17.

De ipa is niet ondertekend. Zet hem met Sideloadly op de telefoon; met een gratis Apple-account moet dat elke 7 dagen opnieuw.
