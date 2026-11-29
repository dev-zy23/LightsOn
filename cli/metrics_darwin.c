//go:build darwin && cgo

#include "metrics_darwin.h"
#include <CoreFoundation/CoreFoundation.h>
#include <IOKit/IOKitLib.h>
#include <IOKit/ps/IOPowerSources.h>
#include <IOKit/ps/IOPSKeys.h>
#include <libproc.h>
#include <mach/mach.h>
#include <mach/mach_time.h>
#include <math.h>
#include <net/if_dl.h>
#include <net/route.h>
#include <stdlib.h>
#include <string.h>
#include <sys/resource.h>
#include <sys/sysctl.h>

static CFTypeRef lo_metric_property(io_registry_entry_t entry, CFStringRef key) {
    return IORegistryEntryCreateCFProperty(entry, key, kCFAllocatorDefault, 0);
}

static int lo_metric_number(CFTypeRef value, double *result) {
    return value && CFGetTypeID(value) == CFNumberGetTypeID()
        && CFNumberGetValue(value, kCFNumberDoubleType, result) && isfinite(*result);
}

void lo_metric_read_system(lo_metric_system *result) {
    memset(result, 0, sizeof(*result));
    host_t host = mach_host_self();
    host_cpu_load_info_data_t cpu;
    mach_msg_type_number_t cpu_count = HOST_CPU_LOAD_INFO_COUNT;
    if (host_statistics(host, HOST_CPU_LOAD_INFO, (host_info_t)&cpu, &cpu_count) == KERN_SUCCESS) {
        result->cpu_user = cpu.cpu_ticks[CPU_STATE_USER];
        result->cpu_system = cpu.cpu_ticks[CPU_STATE_SYSTEM];
        result->cpu_idle = cpu.cpu_ticks[CPU_STATE_IDLE];
        result->cpu_nice = cpu.cpu_ticks[CPU_STATE_NICE];
        result->cpu_valid = 1;
    }
    vm_statistics64_data_t vm;
    mach_msg_type_number_t count = HOST_VM_INFO64_COUNT;
    vm_size_t page_size = 0;
    if (host_statistics64(host, HOST_VM_INFO64, (host_info64_t)&vm, &count) == KERN_SUCCESS
        && host_page_size(host, &page_size) == KERN_SUCCESS && page_size > 0) {
        uint64_t pages = (uint64_t)vm.internal_page_count + vm.wire_count + vm.compressor_page_count;
        pages -= pages < vm.purgeable_count ? pages : vm.purgeable_count;
        result->memory_used = pages * page_size;
        result->compressed = (uint64_t)vm.compressor_page_count * page_size;
        result->memory_valid = 1;
    }
    mach_port_deallocate(mach_task_self(), host);
    size_t memory_size = sizeof(result->memory_total);
    if (sysctlbyname("hw.memsize", &result->memory_total, &memory_size, NULL, 0) != 0)
        result->memory_total = 0;
    size_t pressure_size = sizeof(result->pressure);
    if (sysctlbyname("kern.memorystatus_vm_pressure_level", &result->pressure, &pressure_size, NULL, 0) != 0)
        result->pressure = 0;

    io_iterator_t iterator = 0;
    if (IOServiceGetMatchingServices(kIOMainPortDefault, IOServiceMatching("IOAccelerator"), &iterator) != KERN_SUCCESS) return;
    unsigned int device_count = 0;
    io_registry_entry_t entry;
    while ((entry = IOIteratorNext(iterator))) {
        device_count++;
        CFTypeRef stats = lo_metric_property(entry, CFSTR("PerformanceStatistics"));
        double value;
        if (stats && CFGetTypeID(stats) == CFDictionaryGetTypeID()
            && lo_metric_number(CFDictionaryGetValue((CFDictionaryRef)stats, CFSTR("Device Utilization %")), &value)
            && value >= 0 && value <= 100) {
            result->gpu_percent = value;
            result->gpu_valid = 1;
        }
        if (stats) CFRelease(stats);
        IOObjectRelease(entry);
    }
    IOObjectRelease(iterator);
    // No defensible aggregate for multiple independent accelerator counters.
    if (device_count != 1) result->gpu_valid = 0;
}

static int lo_metric_is_physical_disk(io_registry_entry_t media) {
    io_registry_entry_t driver = 0, device = 0;
    if (IORegistryEntryGetParentEntry(media, kIOServicePlane, &driver) != KERN_SUCCESS) return 0;
    int physical = 0;
    if (IOObjectConformsTo(driver, "IOBlockStorageDriver")
        && IORegistryEntryGetParentEntry(driver, kIOServicePlane, &device) == KERN_SUCCESS) {
        CFTypeRef protocol = lo_metric_property(device, CFSTR("Protocol Characteristics"));
        if (protocol && CFGetTypeID(protocol) == CFDictionaryGetTypeID()) {
            CFTypeRef interconnect = CFDictionaryGetValue((CFDictionaryRef)protocol, CFSTR("Physical Interconnect"));
            CFTypeRef location = CFDictionaryGetValue((CFDictionaryRef)protocol, CFSTR("Physical Interconnect Location"));
            physical = (!interconnect || !CFEqual(interconnect, CFSTR("Virtual Interface")))
                && (interconnect || (location && (CFEqual(location, CFSTR("Internal")) || CFEqual(location, CFSTR("External")))));
        }
        if (protocol) CFRelease(protocol);
        IOObjectRelease(device);
    }
    IOObjectRelease(driver);
    return physical;
}

int lo_metric_devices(int disks, lo_metric_device **items, size_t *count) {
    *items = NULL;
    *count = 0;
    CFMutableDictionaryRef matching = IOServiceMatching(disks ? "IOMedia" : "IONetworkInterface");
    if (!matching) return -1;
    if (disks) CFDictionarySetValue(matching, CFSTR("Whole"), kCFBooleanTrue);
    io_iterator_t iterator = 0;
    if (IOServiceGetMatchingServices(kIOMainPortDefault, matching, &iterator) != KERN_SUCCESS) return -1;
    io_registry_entry_t entry;
    int status = 0;
    while ((entry = IOIteratorNext(iterator))) {
        if (!disks || lo_metric_is_physical_disk(entry)) {
            CFTypeRef name = lo_metric_property(entry, CFSTR("BSD Name"));
            lo_metric_device value = {0};
            if (name && CFGetTypeID(name) == CFStringGetTypeID()
                && CFStringGetCString((CFStringRef)name, value.name, sizeof(value.name), kCFStringEncodingUTF8)
                && IORegistryEntryGetRegistryEntryID(entry, &value.identity) == KERN_SUCCESS) {
                lo_metric_device *grown = realloc(*items, (*count + 1) * sizeof(**items));
                if (!grown) status = -1;
                else { *items = grown; grown[(*count)++] = value; }
            }
            if (name) CFRelease(name);
        }
        IOObjectRelease(entry);
        if (status) break;
    }
    IOObjectRelease(iterator);
    if (status) { free(*items); *items = NULL; *count = 0; }
    return status;
}

void lo_metric_free(void *pointer) { free(pointer); }

static int lo_metric_counter(CFTypeRef value, uint64_t *result) {
    int64_t exact;
    if (!value || CFGetTypeID(value) != CFNumberGetTypeID()
        || !CFNumberGetValue(value, kCFNumberSInt64Type, &exact) || exact < 0) return 0;
    *result = (uint64_t)exact;
    return 1;
}

static int lo_metric_read_disk(io_registry_entry_t media, lo_metric_device *result) {
    if (!lo_metric_is_physical_disk(media)) return 0;
    io_registry_entry_t driver = 0;
    CFTypeRef name = NULL, stats = NULL;
    int status = -1;
    name = lo_metric_property(media, CFSTR("BSD Name"));
    if (!name || CFGetTypeID(name) != CFStringGetTypeID()
        || !CFStringGetCString((CFStringRef)name, result->name, sizeof(result->name), kCFStringEncodingUTF8)
        || IORegistryEntryGetRegistryEntryID(media, &result->identity) != KERN_SUCCESS
        || IORegistryEntryGetParentEntry(media, kIOServicePlane, &driver) != KERN_SUCCESS) goto cleanup;
    stats = lo_metric_property(driver, CFSTR("Statistics"));
    if (!stats || CFGetTypeID(stats) != CFDictionaryGetTypeID()
        || !lo_metric_counter(CFDictionaryGetValue((CFDictionaryRef)stats, CFSTR("Bytes (Read)")), &result->read)
        || !lo_metric_counter(CFDictionaryGetValue((CFDictionaryRef)stats, CFSTR("Bytes (Write)")), &result->written)) goto cleanup;
    status = 1;
cleanup:
    if (stats) CFRelease(stats);
    if (name) CFRelease(name);
    if (driver) IOObjectRelease(driver);
    return status;
}

int lo_metric_disks(lo_metric_device **items, size_t *count) {
    *items = NULL;
    *count = 0;
    CFMutableDictionaryRef matching = IOServiceMatching("IOMedia");
    if (!matching) return -1;
    CFDictionarySetValue(matching, CFSTR("Whole"), kCFBooleanTrue);
    io_iterator_t iterator = 0;
    if (IOServiceGetMatchingServices(kIOMainPortDefault, matching, &iterator) != KERN_SUCCESS) return -1;
    int status = 0;
    io_registry_entry_t entry;
    while ((entry = IOIteratorNext(iterator))) {
        lo_metric_device value = {0};
        int reading = lo_metric_read_disk(entry, &value);
        if (reading < 0) status++;
        if (reading > 0) {
            lo_metric_device *grown = realloc(*items, (*count + 1) * sizeof(**items));
            if (!grown) status = -1;
            else { *items = grown; grown[(*count)++] = value; }
        }
        IOObjectRelease(entry);
        if (status < 0) break;
    }
    IOObjectRelease(iterator);
    if (status < 0) { free(*items); *items = NULL; *count = 0; }
    return status;
}

int lo_metric_network(lo_metric_device **items, size_t *count) {
    *items = NULL;
    *count = 0;
    int selector[] = {CTL_NET, PF_ROUTE, 0, 0, NET_RT_IFLIST2, 0};
    size_t size = 0;
    if (sysctl(selector, sizeof(selector) / sizeof(*selector), NULL, &size, NULL, 0) != 0) return -1;
    if (!size) return 0;
    unsigned char *buffer = malloc(size);
    if (!buffer) return -1;
    int status = sysctl(selector, sizeof(selector) / sizeof(*selector), buffer, &size, NULL, 0);
    if (!status) {
        size_t offset = 0;
        while (offset + 4 <= size) {
            uint16_t length;
            memcpy(&length, buffer + offset, sizeof(length));
            if (length < 4 || length > size - offset) { status = -1; break; }
            if (buffer[offset + 3] == RTM_IFINFO2 && length >= sizeof(struct if_msghdr2)) {
                struct if_msghdr2 header;
                memcpy(&header, buffer + offset, sizeof(header));
                lo_metric_device value = {0};
                if (!(header.ifm_flags & IFF_LOOPBACK) && if_indextoname(header.ifm_index, value.name)) {
                    value.read = header.ifm_data.ifi_ibytes;
                    value.written = header.ifm_data.ifi_obytes;
                    lo_metric_device *grown = realloc(*items, (*count + 1) * sizeof(**items));
                    if (!grown) { status = -1; break; }
                    *items = grown;
                    grown[(*count)++] = value;
                }
            }
            offset += length;
        }
    }
    free(buffer);
    if (status) { free(*items); *items = NULL; *count = 0; }
    return status;
}

int lo_metric_read_process(int32_t pid, lo_metric_process *result) {
    struct rusage_info_v0 usage;
    if (proc_pid_rusage(pid, RUSAGE_INFO_V0, (rusage_info_t *)&usage) != 0) return -1;
    mach_timebase_info_data_t timebase;
    if (mach_timebase_info(&timebase) != KERN_SUCCESS || !timebase.denom) return -1;
    result->started_at = usage.ri_proc_start_abstime;
    result->resident_bytes = usage.ri_resident_size;
    // Convert raw Mach ticks exactly once; gopsutil Times() is already converted and is not used here.
    result->cpu_seconds = ((double)usage.ri_user_time + (double)usage.ri_system_time)
        * (double)timebase.numer / (double)timebase.denom / 1e9;
    return 0;
}

#if defined(__arm64__)
static uint32_t lo_metric_fourcc(const char *value) {
    return (uint32_t)(unsigned char)value[0] << 24 | (uint32_t)(unsigned char)value[1] << 16
        | (uint32_t)(unsigned char)value[2] << 8 | (uint32_t)(unsigned char)value[3];
}

static int lo_metric_smc_call(io_connect_t connection, unsigned char *input, unsigned char *output) {
    size_t size = 80;
    memset(output, 0, size);
    return IOConnectCallStructMethod(connection, 2, input, 80, output, &size) == KERN_SUCCESS
        && size == 80 && output[40] == 0;
}

static int lo_metric_smc_temperature(io_connect_t connection, const char *key, double *value) {
    unsigned char request[80] = {0}, response[80];
    uint32_t word = lo_metric_fourcc(key);
    memcpy(request, &word, sizeof(word));
    request[42] = 9; // Read metadata, then read bytes. No write command is used.
    if (!lo_metric_smc_call(connection, request, response)) return 0;
    uint32_t length, type;
    memcpy(&length, response + 28, sizeof(length));
    memcpy(&type, response + 32, sizeof(type));
    if (!((length == 4 && type == lo_metric_fourcc("flt ")) || (length == 2 && type == lo_metric_fourcc("sp78")))) return 0;
    memcpy(request + 28, &length, sizeof(length));
    request[42] = 5;
    if (!lo_metric_smc_call(connection, request, response)) return 0;
    if (length == 4) { float raw; memcpy(&raw, response + 48, sizeof(raw)); *value = raw; }
    else { int16_t raw = (int16_t)((uint16_t)response[48] << 8 | response[49]); *value = (double)raw / 256; }
    return isfinite(*value) && *value > 0 && *value < 150;
}
#endif

static void lo_metric_m5_temperatures(lo_metric_power *result) {
    (void)result;
#if defined(__arm64__)
    char brand[128] = {0};
    size_t size = sizeof(brand);
    if (sysctlbyname("machdep.cpu.brand_string", brand, &size, NULL, 0) != 0 || strcmp(brand, "Apple M5") != 0) return;
    io_service_t service = IOServiceGetMatchingService(kIOMainPortDefault, IOServiceMatching("AppleSMC"));
    if (!service) return;
    io_connect_t connection = 0;
    kern_return_t status = IOServiceOpen(service, mach_task_self(), 0, &connection);
    IOObjectRelease(service);
    if (status != KERN_SUCCESS) return;
    const char *cpu[] = {"Tp00", "Tp04", "Tp08", "Tp0C", "Tp0G", "Te04", "Te08", "Te0C", "Te0R"};
    const char *gpu[] = {"Tg0U", "Tg0X", "Tg0d", "Tg0g", "Tg0j", "Tg1Y", "Tg1c", "Tg1g"};
    double value;
    for (size_t i = 0; i < sizeof(cpu) / sizeof(*cpu); i++) {
        if (lo_metric_smc_temperature(connection, cpu[i], &value)) {
            if (!result->cpu_temperature_valid || value > result->cpu_temperature) result->cpu_temperature = value;
            result->cpu_temperature_valid = 1;
        }
    }
    for (size_t i = 0; i < sizeof(gpu) / sizeof(*gpu); i++) {
        if (lo_metric_smc_temperature(connection, gpu[i], &value)) {
            if (!result->gpu_temperature_valid || value > result->gpu_temperature) result->gpu_temperature = value;
            result->gpu_temperature_valid = 1;
        }
    }
    IOServiceClose(connection);
#endif
}

void lo_metric_read_power(lo_metric_power *result) {
    memset(result, 0, sizeof(*result));
    CFTypeRef info = IOPSCopyPowerSourcesInfo();
    CFArrayRef sources = info ? IOPSCopyPowerSourcesList(info) : NULL;
    if (sources) {
        for (CFIndex i = 0; i < CFArrayGetCount(sources); i++) {
            CFDictionaryRef description = IOPSGetPowerSourceDescription(info, CFArrayGetValueAtIndex(sources, i));
            if (!description) continue;
            CFTypeRef type = CFDictionaryGetValue(description, CFSTR(kIOPSTypeKey));
            if (!type || !CFEqual(type, CFSTR(kIOPSInternalBatteryType))) continue;
            double current, maximum;
            if (lo_metric_number(CFDictionaryGetValue(description, CFSTR(kIOPSCurrentCapacityKey)), &current)
                && lo_metric_number(CFDictionaryGetValue(description, CFSTR(kIOPSMaxCapacityKey)), &maximum) && maximum > 0) {
                result->battery_percent = fmin(100, fmax(0, 100 * current / maximum));
                result->battery_valid = 1;
            }
            CFTypeRef charging = CFDictionaryGetValue(description, CFSTR(kIOPSIsChargingKey));
            if (charging && CFGetTypeID(charging) == CFBooleanGetTypeID()) {
                result->charging_valid = 1;
                result->charging = CFBooleanGetValue(charging);
            }
            break;
        }
        CFRelease(sources);
    }
    if (info) CFRelease(info);
    io_service_t battery = IOServiceGetMatchingService(kIOMainPortDefault, IOServiceMatching("AppleSmartBattery"));
    if (battery) {
        CFTypeRef raw = lo_metric_property(battery, CFSTR("Temperature"));
        double value;
        if (lo_metric_number(raw, &value) && value >= 2331 && value <= 3732) {
            result->battery_temperature = value / 10 - 273.15;
            result->battery_temperature_valid = 1;
        }
        if (raw) CFRelease(raw);
        IOObjectRelease(battery);
    }
    lo_metric_m5_temperatures(result);
}
