#include "telefoon.h"

#include "gguf.h"
#include "ggml.h"
extern "C" {
#include "sha256/sha256.h"
}

#include <cpp-httplib/httplib.h>
#include <nlohmann/json.hpp>

#include <atomic>
#include <chrono>
#include <csignal>
#include <cstring>
#include <deque>
#include <filesystem>
#include <fstream>
#include <map>
#include <mutex>
#include <regex>
#include <thread>

int  llama_server(int argc, char ** argv);
void llama_server_terminate();

namespace fs = std::filesystem;
using json = nlohmann::ordered_json;
using clk  = std::chrono::steady_clock;

namespace {

fs::path     g_dir;
int          g_port = 0;
tw_platform  g_pf   = {};

std::mutex              g_log_mu;
std::deque<std::string> g_log;

void log_line(const std::string & text) {
    std::lock_guard<std::mutex> lk(g_log_mu);
    size_t a = 0;
    while (a < text.size()) {
        size_t b = text.find('\n', a);
        if (b == std::string::npos) b = text.size();
        if (b > a) g_log.push_back(text.substr(a, b - a));
        a = b + 1;
    }
    while (g_log.size() > 400) g_log.pop_front();
}

// Het eind van een tekstbestand, in regels.
std::vector<std::string> tail(const fs::path & f, int64_t bytes) {
    std::vector<std::string> out;
    std::ifstream in(f, std::ios::binary);
    if (!in) return out;
    in.seekg(0, std::ios::end); const int64_t n = in.tellg();
    in.seekg(std::max<int64_t>(0, n - bytes));
    std::string l;
    while (std::getline(in, l)) out.push_back(l);
    return out;
}

std::string sha256_of(std::istream & in) {
    sha256_t h; sha256_init(&h);
    std::vector<char> buf(1 << 20);
    while (in.read(buf.data(), (std::streamsize) buf.size()) || in.gcount()) sha256_update(&h, (const unsigned char *) buf.data(), (size_t) in.gcount());
    unsigned char d[32]; sha256_final(&h, d);
    std::string s; char x[3];
    for (unsigned char c : d) { snprintf(x, sizeof(x), "%02x", c); s += x; }
    return s;
}

struct bad : std::runtime_error { using std::runtime_error::runtime_error; };

// ---------------------------------------------------------------- bestanden

// Een pad binnen de modellenmap; alles wat daar buiten wijst wordt geweigerd.
fs::path model_path(const std::string & rel) {
    static const std::regex part("[A-Za-z0-9 ._()+=@,-]{1,200}");
    fs::path out = g_dir / "modellen";
    size_t a = 0; int depth = 0;
    while (a <= rel.size()) {
        size_t b = rel.find('/', a);
        if (b == std::string::npos) b = rel.size();
        const std::string p = rel.substr(a, b - a);
        if (p == "." || p == ".." || !std::regex_match(p, part) || ++depth > 8) throw bad("Deze bestandsnaam kan niet: " + rel);
        out /= p;
        a = b + 1;
    }
    return out;
}

// Wat moet er per token uit het geheugen gelezen worden? Bij een mixture-of-experts is dat maar een deel van het model.
json describe(const fs::path & file) {
    json d = json::object();
    struct gguf_init_params ip = { true, nullptr };
    gguf_context * g = gguf_init_from_file(file.string().c_str(), ip);
    if (!g) return d;
    auto str = [&](const char * k) { const int64_t i = gguf_find_key(g, k); return i >= 0 && gguf_get_kv_type(g, i) == GGUF_TYPE_STRING ? std::string(gguf_get_val_str(g, i)) : std::string(); };
    auto num = [&](const std::string & k) -> int64_t {
        const int64_t i = gguf_find_key(g, k.c_str());
        if (i < 0) return 0;
        switch (gguf_get_kv_type(g, i)) {
            case GGUF_TYPE_UINT32: return gguf_get_val_u32(g, i);
            case GGUF_TYPE_INT32:  return gguf_get_val_i32(g, i);
            case GGUF_TYPE_UINT64: return (int64_t) gguf_get_val_u64(g, i);
            default: return 0;
        }
    };
    const std::string arch = str("general.architecture");
    const int64_t ctx = num(arch + ".context_length"), experts = num(arch + ".expert_count"), used = num(arch + ".expert_used_count");
    int64_t dense = 0, moe = 0, embd = 0; bool output = false;
    for (int64_t i = 0; i < gguf_get_n_tensors(g); i++) {
        const std::string n = gguf_get_tensor_name(g, i);
        const int64_t s = (int64_t) gguf_get_tensor_size(g, i);
        if (n == "output.weight") output = true;
        if (n.rfind("token_embd", 0) == 0 || n.rfind("per_layer_token_embd", 0) == 0) { if (n == "token_embd.weight") embd = s; }
        else if (n.find("_exps") != std::string::npos) moe += s;
        else dense += s;
    }
    gguf_free(g);
    if (!output) dense += embd;   // dan doet de invoertabel ook dienst als uitvoerlaag
    d["arch"] = arch;
    d["ctx"] = ctx;
    d["moe"] = experts > 0;
    d["bytes_per_token"] = dense + (experts > 0 ? moe * used / experts : moe);
    return d;
}

json list_models() {
    static std::map<std::string, std::pair<int64_t, json>> cache;
    static std::mutex mu;
    json out = json::array();
    const fs::path root = g_dir / "modellen";
    std::error_code ec;
    for (const auto & e : fs::directory_iterator(root, ec)) {
        const std::string name = e.path().filename().string();
        if (name.empty() || name[0] == '.') continue;
        json m = {{"name", name}};
        int64_t size = 0; bool complete = true;
        if (e.is_directory()) {
            for (const auto & f : fs::recursive_directory_iterator(e.path(), ec)) {
                if (!f.is_regular_file()) continue;
                size += (int64_t) f.file_size();
                if (f.path().extension() == ".deel") complete = false;
            }
            // de laptop zet dit bestand er als laatste bij
            m["kind"] = "beeld"; m["complete"] = complete && fs::exists(e.path() / "compleet.json");
        } else {
            const bool part = e.path().extension() == ".deel";
            size = (int64_t) e.file_size();
            m["kind"] = "taal"; m["complete"] = !part;
            if (part) m["name"] = e.path().stem().string();
            else if (e.path().extension() == ".gguf") {
                std::lock_guard<std::mutex> lk(mu);
                auto it = cache.find(name);
                if (it == cache.end() || it->second.first != size) it = cache.insert_or_assign(name, std::make_pair(size, describe(e.path()))).first;
                m.update(it->second.second);
            }
        }
        m["size"] = size;
        out.push_back(m);
    }
    return out;
}

// ---------------------------------------------------------------- taalmodel

struct {
    std::mutex  mu;                 // een start of stop tegelijk
    std::thread th;
    std::atomic<bool> running{false}, ready{false};
    std::atomic<int>  exit_code{0};
    std::mutex  info_mu;
    json        opts;               // waarmee hij nu draait
    std::string error;
} g_llm;

int llm_port() { return g_port + 1; }

bool llm_healthy() {
    httplib::Client c("127.0.0.1", llm_port());
    c.set_connection_timeout(1); c.set_read_timeout(2);
    auto r = c.Get("/health");
    return r && r->status == 200;
}

void llm_stop_locked() {
    if (g_llm.th.joinable()) {
        // tijdens het laden luistert de server nog niet naar een stopverzoek
        const auto end = clk::now() + std::chrono::seconds(180);
        while (g_llm.running && !g_llm.ready && clk::now() < end) {
            if (llm_healthy()) g_llm.ready = true;
            else std::this_thread::sleep_for(std::chrono::milliseconds(100));
        }
        if (g_llm.running) llama_server_terminate();
        g_llm.th.join();
    }
    g_llm.running = false; g_llm.ready = false;
}

int64_t pick(const json & o, const char * k, int64_t def, int64_t lo, int64_t hi) {
    const int64_t v = o.contains(k) && o[k].is_number() ? o[k].get<int64_t>() : def;
    if (v < lo || v > hi) throw bad(std::string("Waarde buiten bereik: ") + k);
    return v;
}
std::string pick(const json & o, const char * k, const std::string & def, std::initializer_list<const char *> ok) {
    const std::string v = o.contains(k) && o[k].is_string() ? o[k].get<std::string>() : def;
    for (auto * x : ok) if (v == x) return v;
    throw bad(std::string("Onbekende waarde: ") + k);
}

// Alleen bekende opties: een fout argument zou llama.cpp de hele app laten afsluiten.
std::vector<std::string> llm_args(const json & o) {
    const fs::path file = model_path(o.value("model", ""));
    if (!fs::is_regular_file(file) || file.extension() != ".gguf") throw bad("Dit model staat niet op de telefoon.");
    std::vector<std::string> a = {
        "llama-server", "--host", "127.0.0.1", "--port", std::to_string(llm_port()),
        "--model", file.string(), "--alias", o.value("model", ""),
        "--parallel", "1", "--fit", "off", "--cache-ram", "0", "--no-ui", "--log-file", (g_dir / "taalmodel.log").string(),
        "--ctx-size",      std::to_string(pick(o, "ctx", 8192, 512, 131072)),
        "--n-gpu-layers",  std::to_string(pick(o, "ngl", 99, 0, 999)),
        "--batch-size",    std::to_string(pick(o, "batch", 2048, 32, 4096)),
        "--ubatch-size",   std::to_string(pick(o, "ubatch", 512, 32, 4096)),
        "--threads",       std::to_string(pick(o, "threads", 2, 1, 16)),
        "--threads-batch", std::to_string(pick(o, "threads", 2, 1, 16)),
        "--flash-attn",    pick(o, "fa", "on", {"on", "off", "auto"}),
        "--cache-type-k",  pick(o, "kv", "f16", {"f16", "q8_0"}),
        "--cache-type-v",  pick(o, "kv", "f16", {"f16", "q8_0"}),
        "--reasoning",     pick(o, "reasoning", "off", {"on", "off", "auto"}),
    };
    const std::string spec = pick(o, "spec", "uit", {"uit", "ngram-mod", "draft"});
    if (spec == "ngram-mod") { a.insert(a.end(), {"--spec-type", "ngram-mod"}); }
    if (spec == "draft") {
        const fs::path d = model_path(o.value("draft", ""));
        if (!fs::is_regular_file(d)) throw bad("Het hulpmodel staat niet op de telefoon.");
        a.insert(a.end(), {"--spec-draft-model", d.string(), "--spec-draft-ngl", "99", "--spec-draft-n-max", std::to_string(pick(o, "draft_max", 4, 1, 32))});
    }
    return a;
}

void llm_start(const json & o) {
    std::lock_guard<std::mutex> lk(g_llm.mu);
    const auto args = llm_args(o);
    llm_stop_locked();
    if (g_pf.image_unload) g_pf.image_unload();   // samen passen ze niet in het geheugen
    { std::lock_guard<std::mutex> l2(g_llm.info_mu); g_llm.opts = o; g_llm.error.clear(); }
    g_llm.running = true; g_llm.exit_code = 0;
    g_llm.th = std::thread([args] {
        std::vector<char *> argv;
        for (auto & s : args) argv.push_back(const_cast<char *>(s.c_str()));
        int rc = 1; std::string err;
        try { rc = llama_server((int) argv.size(), argv.data()); }
        catch (const std::exception & e) { err = e.what(); }
        g_llm.exit_code = rc;
        if (rc != 0) {
            std::lock_guard<std::mutex> l2(g_llm.info_mu);
            g_llm.error = "Het model kon niet laden. " + (err.empty() ? std::string("Waarschijnlijk is het te groot of kent deze versie het type niet; het logboek zegt meer.") : err);
        }
        g_llm.ready = false; g_llm.running = false;
    });
    // De eerste keer moeten de GPU-programma's nog vertaald worden; daarom ruim de tijd.
    const auto end = clk::now() + std::chrono::seconds(300);
    while (g_llm.running && clk::now() < end) {
        if (llm_healthy()) { g_llm.ready = true; return; }
        std::this_thread::sleep_for(std::chrono::milliseconds(100));
    }
    std::lock_guard<std::mutex> l2(g_llm.info_mu);
    throw std::runtime_error(g_llm.error.empty() ? "Het model was na vijf minuten nog niet geladen." : g_llm.error);
}

// ---------------------------------------------------------------- beeld

struct {
    std::mutex mu;
    std::string state = "leeg", error, png;   // leeg, bezig, klaar, fout
    int step = 0, steps = 0; double seconds = 0; int64_t id = 0;
} g_img;

json image_status() {
    std::lock_guard<std::mutex> lk(g_img.mu);
    return {{"id", g_img.id}, {"state", g_img.state}, {"step", g_img.step}, {"steps", g_img.steps}, {"seconds", g_img.seconds}, {"error", g_img.error}};
}

int64_t image_start(const json & o) {
    if (!g_pf.image) throw bad("Afbeeldingen maken kan op dit toestel niet.");
    const std::string prompt = o.value("prompt", "");
    if (prompt.empty() || prompt.size() > 2000) throw bad("Beschrijf de afbeelding in maximaal 2.000 tekens.");
    const fs::path dir = model_path(o.value("model", ""));
    if (!fs::exists(dir / "compleet.json")) throw bad("Dit beeldmodel staat niet of niet helemaal op de telefoon.");
    int64_t id;
    {
        std::lock_guard<std::mutex> lk(g_img.mu);
        if (g_img.state == "bezig") throw bad("Er wordt al een afbeelding gemaakt.");
        id = ++g_img.id; g_img.state = "bezig"; g_img.error.clear(); g_img.png.clear(); g_img.step = 0;
        g_img.steps = (int) pick(o, "steps", 20, 1, 60);
    }
    { std::lock_guard<std::mutex> lk(g_llm.mu); llm_stop_locked(); }
    json j = {{"dir", dir.string()}, {"prompt", prompt}, {"negative", o.value("negative", "")}, {"steps", pick(o, "steps", 20, 1, 60)},
              {"seed", pick(o, "seed", 0, 0, 4294967295LL)}, {"guidance", o.value("guidance", 7.5)}, {"units", pick(o, "units", "ne", {"ne", "gpu", "alles"})}};
    g_pf.image(j.dump().c_str());
    return id;
}

// ---------------------------------------------------------------- http

json platform_json(char * (*fn)(void)) {
    if (!fn) return json::object();
    char * s = fn();
    json j = json::parse(s ? s : "{}", nullptr, false);
    free(s);
    return j.is_discarded() ? json::object() : j;
}

json status() {
    json j = {{"app", "iphone-werkpaard"}, {"protocol", 1}, {"device", platform_json(g_pf.info)}, {"image", image_status()}};
    std::lock_guard<std::mutex> lk(g_llm.info_mu);
    j["llm"] = {{"state", g_llm.ready ? "klaar" : g_llm.running ? "laden" : "uit"}, {"options", g_llm.opts}, {"error", g_llm.error}};
    std::error_code ec;
    const auto sp = fs::space(g_dir, ec);
    j["free_disk"] = ec ? 0 : (int64_t) sp.available;
    return j;
}

httplib::Server g_http;

void reply(httplib::Response & res, const json & j, int code = 200) {
    res.status = code;
    res.set_content(j.dump(-1, ' ', false, json::error_handler_t::replace), "application/json");
}

void routes() {
    g_http.set_payload_max_length(64ull << 20);   // bestanden komen in stukken van hooguit 64 MB
    g_http.set_read_timeout(120); g_http.set_write_timeout(600);
    g_http.set_exception_handler([](const httplib::Request &, httplib::Response & res, std::exception_ptr ep) {
        try { std::rethrow_exception(ep); }
        catch (const bad & e)            { reply(res, {{"error", e.what()}}, 400); }
        catch (const json::exception &)  { reply(res, {{"error", "Ongeldige aanvraag."}}, 400); }
        catch (const std::exception & e) { reply(res, {{"error", e.what()}}, 500); }
    });
    // Een webpagina in Safari op de telefoon zelf mag hier niet bij; die stuurt altijd een Origin mee.
    g_http.set_pre_routing_handler([](const httplib::Request & req, httplib::Response & res) {
        if (req.has_header("Origin")) { reply(res, {{"error", "Niet toegestaan."}}, 403); return httplib::Server::HandlerResponse::Handled; }
        return httplib::Server::HandlerResponse::Unhandled;
    });

    g_http.Get("/ping", [](const httplib::Request &, httplib::Response & res) { res.set_content("ok", "text/plain"); });
    g_http.Get("/status", [](const httplib::Request &, httplib::Response & res) { reply(res, status()); });
    g_http.Get("/models", [](const httplib::Request &, httplib::Response & res) { reply(res, {{"models", list_models()}}); });
    g_http.Get("/log", [](const httplib::Request &, httplib::Response & res) {
        json lines = json::array();
        { std::lock_guard<std::mutex> lk(g_log_mu); for (auto & l : g_log) lines.push_back(l); }
        for (auto & l : tail(g_dir / "taalmodel.log", 24000)) lines.push_back(l);
        reply(res, {{"lines", lines}});
    });
    g_http.Get("/bandwidth", [](const httplib::Request &, httplib::Response & res) { reply(res, platform_json(g_pf.bandwidth)); });

    // Uploaden: GET /part zegt waar we waren, PUT /part voegt toe, POST /finish controleert en hernoemt.
    g_http.Get("/part", [](const httplib::Request & req, httplib::Response & res) {
        const fs::path f = model_path(req.get_param_value("path"));
        std::error_code ec;
        const bool done = fs::is_regular_file(f, ec);
        const fs::path part = f.string() + ".deel";
        reply(res, {{"done", done}, {"size", done ? (int64_t) fs::file_size(f) : fs::exists(part) ? (int64_t) fs::file_size(part) : 0}});
    });
    g_http.Put("/part", [](const httplib::Request & req, httplib::Response & res, const httplib::ContentReader & read) {
        const fs::path f = model_path(req.get_param_value("path")), part = f.string() + ".deel";
        const int64_t off = std::stoll(req.get_param_value("offset"));
        fs::create_directories(f.parent_path());
        const int64_t have = fs::exists(part) ? (int64_t) fs::file_size(part) : 0;
        if (off != have) { reply(res, {{"error", "Verkeerde plek"}, {"size", have}}, 409); return; }
        std::ofstream out(part, std::ios::binary | std::ios::app);
        bool ok = out.good();
        read([&](const char * d, size_t n) { out.write(d, (std::streamsize) n); ok = ok && out.good(); return ok; });
        out.close();
        if (!ok || out.fail()) throw std::runtime_error("Schrijven op de telefoon mislukte. Is de opslag vol?");
        reply(res, {{"size", (int64_t) fs::file_size(part)}});
    });
    g_http.Post("/finish", [](const httplib::Request & req, httplib::Response & res) {
        const json b = json::parse(req.body);
        const fs::path f = model_path(b.at("path").get<std::string>()), part = f.string() + ".deel";
        if (!fs::exists(part)) { fs::create_directories(f.parent_path()); std::ofstream(part).close(); }   // een leeg bestand telt ook
        const std::string want = b.value("sha256", "");
        if ((int64_t) fs::file_size(part) != b.at("size").get<int64_t>()) throw bad("Het bestand is niet compleet.");
        if (!want.empty()) {
            std::ifstream in(part, std::ios::binary);
            std::string got = sha256_of(in);
            if (got != want) { fs::remove(part); throw std::runtime_error("Het bestand kwam beschadigd aan en is verwijderd. Stuur het opnieuw."); }
        }
        fs::rename(part, f);
        reply(res, {{"ok", true}});
    });
    g_http.Get("/file", [](const httplib::Request & req, httplib::Response & res) {
        const fs::path f = model_path(req.get_param_value("path"));
        if (!fs::is_regular_file(f)) throw bad("Dit bestand staat niet op de telefoon.");
        auto in = std::make_shared<std::ifstream>(f, std::ios::binary);
        res.set_content_provider((size_t) fs::file_size(f), "application/octet-stream", [in](size_t off, size_t len, httplib::DataSink & sink) {
            std::vector<char> buf(std::min(len, (size_t) 1 << 20));
            in->clear(); in->seekg((std::streamoff) off);
            in->read(buf.data(), (std::streamsize) buf.size());
            const auto n = in->gcount();
            return n > 0 && sink.write(buf.data(), (size_t) n);
        });
    });
    g_http.Post("/delete", [](const httplib::Request & req, httplib::Response & res) {
        const std::string name = json::parse(req.body).at("name").get<std::string>();
        if (name.find('/') != std::string::npos) throw bad("Alleen een heel model kan weg.");
        const fs::path f = model_path(name);
        {
            std::lock_guard<std::mutex> lk(g_llm.mu);
            json o; { std::lock_guard<std::mutex> l2(g_llm.info_mu); o = g_llm.opts; }
            if (g_llm.running && (o.value("model", "") == name || o.value("draft", "") == name)) llm_stop_locked();
        }
        fs::remove_all(f); fs::remove(f.string() + ".deel");
        reply(res, {{"ok", true}});
    });

    g_http.Post("/start", [](const httplib::Request & req, httplib::Response & res) { llm_start(json::parse(req.body)); reply(res, {{"ok", true}}); });
    g_http.Post("/stop",  [](const httplib::Request &, httplib::Response & res) { std::lock_guard<std::mutex> lk(g_llm.mu); llm_stop_locked(); reply(res, {{"ok", true}}); });

    g_http.Post("/image", [](const httplib::Request & req, httplib::Response & res) { reply(res, {{"id", image_start(json::parse(req.body))}}); });
    g_http.Post("/image-stop", [](const httplib::Request &, httplib::Response & res) { if (g_pf.image_stop) g_pf.image_stop(); reply(res, {{"ok", true}}); });
    g_http.Get("/image-status", [](const httplib::Request &, httplib::Response & res) { reply(res, image_status()); });
    g_http.Get("/image.png", [](const httplib::Request &, httplib::Response & res) {
        std::lock_guard<std::mutex> lk(g_img.mu);
        if (g_img.png.empty()) throw bad("Er is nog geen afbeelding.");
        res.set_content(g_img.png, "image/png");
    });
}

} // namespace

extern "C" {

int tw_start(const char * dir, int port, const tw_platform * platform) {
    g_dir = dir; g_port = port;
    if (platform) g_pf = *platform;
    std::error_code ec;
    fs::create_directories(g_dir / "modellen", ec);
    signal(SIGPIPE, SIG_IGN);   // een weggevallen kabel mag de app niet afsluiten
    routes();
    if (!g_http.bind_to_port("127.0.0.1", port)) return 1;
    std::thread([] {
        for (;;) {   // iOS sluit verbindingen van een gepauzeerde app; daarna opnieuw beginnen
            g_http.listen_after_bind();
            do std::this_thread::sleep_for(std::chrono::milliseconds(300)); while (!g_http.bind_to_port("127.0.0.1", g_port));
            log_line("besturing opnieuw gestart");
        }
    }).detach();
    log_line("besturing luistert op poort " + std::to_string(port));
    return 0;
}

void tw_wake(void) {
    static std::atomic<bool> busy{false};
    if (busy.exchange(true)) return;
    std::thread([] {
        std::this_thread::sleep_for(std::chrono::milliseconds(500));
        httplib::Client c("127.0.0.1", g_port);
        c.set_connection_timeout(2); c.set_read_timeout(3);
        if (!c.Get("/ping")) g_http.stop();
        std::unique_lock<std::mutex> lk(g_llm.mu, std::try_to_lock);
        if (lk && g_llm.running && g_llm.ready && !llm_healthy()) {
            json o; { std::lock_guard<std::mutex> l2(g_llm.info_mu); o = g_llm.opts; }
            llm_stop_locked(); lk.unlock();
            try { llm_start(o); } catch (const std::exception & e) { log_line(e.what()); }
        }
        busy = false;
    }).detach();
}

void tw_image_progress(int step, int steps) { std::lock_guard<std::mutex> lk(g_img.mu); g_img.step = step; g_img.steps = steps; }
void tw_image_done(const uint8_t * png, int64_t size, double seconds) {
    std::lock_guard<std::mutex> lk(g_img.mu);
    g_img.png.assign((const char *) png, (size_t) size); g_img.seconds = seconds; g_img.state = "klaar";
}
void tw_image_failed(const char * message) { std::lock_guard<std::mutex> lk(g_img.mu); g_img.state = "fout"; g_img.error = message ? message : "Onbekende fout"; }
char * tw_status(void) { return strdup(status().dump(-1, ' ', false, json::error_handler_t::replace).c_str()); }

}
