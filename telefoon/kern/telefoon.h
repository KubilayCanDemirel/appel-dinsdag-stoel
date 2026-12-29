// De kern van de telefoon-app. Los van iOS, zodat hij ook op Linux te testen is.
#pragma once
#include <stdint.h>
#ifdef __cplusplus
extern "C" {
#endif

typedef struct {
    char * (*info)(void);              // JSON-object met toestelgegevens; wordt met free() opgeruimd
    void   (*image)(const char * json); // maak een afbeelding; meldt zich met tw_image_*; keert meteen terug
    void   (*image_stop)(void);
    void   (*image_unload)(void);      // geef het geheugen van het beeldmodel vrij; keert terug als dat klaar is
    char * (*bandwidth)(void);         // JSON met de gemeten geheugensnelheid
} tw_platform;

// Start de besturing op 127.0.0.1:port. Vanaf de kabel is die bereikbaar, vanaf wifi niet.
int  tw_start(const char * dir, int port, const tw_platform * platform);
void tw_wake(void);                    // de app komt weer op de voorgrond: herstel wat iOS intussen heeft gesloten
void tw_image_progress(int step, int steps);
void tw_image_done(const uint8_t * png, int64_t size, double seconds);
void tw_image_failed(const char * message);
char * tw_status(void);                // voor het scherm van de telefoon; opruimen met free()

#ifdef __cplusplus
}
#endif
