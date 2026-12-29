// Draait de telefoonkern op een gewone computer: kern-test <map> <poort>
#include "telefoon.h"
#include <chrono>
#include <cstdlib>
#include <cstring>
#include <string>
#include <thread>
#include <atomic>

static std::atomic<bool> stop{false};
static const unsigned char PNG[] = {0x89,'P','N','G',13,10,26,10,0,0,0,13,'I','H','D','R',0,0,0,1,0,0,0,1,8,2,0,0,0,0x90,0x77,0x53,0xDE,0,0,0,12,'I','D','A','T',8,0xD7,0x63,0xF8,0xCF,0xC0,0,0,3,1,1,0,0x18,0xDD,0x8D,0xB0,0,0,0,0,'I','E','N','D',0xAE,0x42,0x60,0x82};

int main(int argc, char ** argv) {
    if (argc < 3) return 1;
    tw_platform p = {};
    p.info = [] { return strdup("{\"name\":\"nep-iPhone\",\"ios\":\"27.0\",\"memory\":6000000000,\"available\":3000000000,\"thermal\":0,\"battery\":80}"); };
    p.bandwidth = [] { return strdup("{\"gpu\":42.0,\"cpu\":30.0}"); };
    p.image_stop = [] { stop = true; };
    p.image_unload = [] {};
    p.image = [](const char * json) {
        std::string j = json; stop = false;
        std::thread([j] {
            for (int i = 1; i <= 20; i++) { if (stop) { tw_image_failed("Gestopt"); return; } tw_image_progress(i, 20); std::this_thread::sleep_for(std::chrono::milliseconds(80)); }
            if (j.find("mislukt") != std::string::npos) tw_image_failed("Te weinig geheugen"); else tw_image_done(PNG, sizeof(PNG), 1.6);
        }).detach();
    };
    if (tw_start(argv[1], atoi(argv[2]), &p)) return 2;
    std::this_thread::sleep_for(std::chrono::hours(24));
}
