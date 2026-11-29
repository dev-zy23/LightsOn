#ifndef LIGHTSON_METRICS_DARWIN_H
#define LIGHTSON_METRICS_DARWIN_H
#include <stdint.h>
#include <stddef.h>
#include <net/if.h>

typedef struct {
    uint64_t identity;
    char name[IF_NAMESIZE];
    uint64_t read, written;
} lo_metric_device;

typedef struct {
    int cpu_valid;
    uint32_t cpu_user, cpu_system, cpu_idle, cpu_nice;
    int gpu_valid;
    double gpu_percent;
    int memory_valid;
    uint64_t memory_used;
    uint64_t compressed;
    uint64_t memory_total;
    int pressure;
} lo_metric_system;

typedef struct {
    int battery_valid;
    double battery_percent;
    int charging_valid;
    int charging;
    int cpu_temperature_valid;
    double cpu_temperature;
    int gpu_temperature_valid;
    double gpu_temperature;
    int battery_temperature_valid;
    double battery_temperature;
} lo_metric_power;

typedef struct {
    uint64_t started_at;
    double cpu_seconds;
    uint64_t resident_bytes;
} lo_metric_process;

void lo_metric_read_system(lo_metric_system *result);
void lo_metric_read_power(lo_metric_power *result);
int lo_metric_read_process(int32_t pid, lo_metric_process *result);
int lo_metric_devices(int disks, lo_metric_device **items, size_t *count);
// Returns skipped read failures, or -1 on failure of the entire query.
int lo_metric_disks(lo_metric_device **items, size_t *count);
int lo_metric_network(lo_metric_device **items, size_t *count);
void lo_metric_free(void *pointer);
#endif
