#include "thirsty/ring.h"

#include <string.h>

void ring_init(ring_t *g) { memset(g, 0, sizeof(*g)); }

int ring_push(ring_t *g, const reading_t *r) {
    if (g->count == RING_CAP) {
        g->r[g->head] = *r;
        g->head = (uint16_t)((g->head + 1) % RING_CAP);
        return 1;
    }
    g->r[(g->head + g->count) % RING_CAP] = *r;
    g->count++;
    return 0;
}

const reading_t *ring_at(const ring_t *g, uint16_t i) { return &g->r[(g->head + i) % RING_CAP]; }

void ring_drop(ring_t *g, uint16_t n) {
    if (n > g->count) n = g->count;
    g->head = (uint16_t)((g->head + n) % RING_CAP);
    g->count = (uint16_t)(g->count - n);
}

int ring_ok(const ring_t *g) { return g->head < RING_CAP && g->count <= RING_CAP; }
