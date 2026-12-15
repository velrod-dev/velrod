-- What Velrod reads of each node itself over SSH, beyond its kubelet: the load, the CPU time spent waiting for I/O or
-- taken by a virtual machine's host, the busiest core, the disks' throughput, operations and busy time, and the
-- packets the physical network interfaces dropped; with when the node booted and its local filesystems.

-- +goose Up
ALTER TABLE node_samples
    -- The 1-minute load average
    ADD COLUMN load real,
    -- Cores' worth of time, and the share of the time the busiest core was busy, from 0 to 1
    ADD COLUMN cpu_iowait real,
    ADD COLUMN cpu_steal real,
    ADD COLUMN cpu_busiest_core real,
    -- Bytes and operations a second over the node's disks, and the share of the time the busiest one was busy
    ADD COLUMN disk_read real,
    ADD COLUMN disk_written real,
    ADD COLUMN disk_reads real,
    ADD COLUMN disk_writes real,
    ADD COLUMN disk_busy real,
    -- Packets a second, over the node's physical network interfaces
    ADD COLUMN network_drops real;

ALTER TABLE node_samples_5m
    ADD COLUMN load real,
    ADD COLUMN cpu_iowait real,
    ADD COLUMN cpu_steal real,
    ADD COLUMN cpu_busiest_core real,
    ADD COLUMN disk_read real,
    ADD COLUMN disk_written real,
    ADD COLUMN disk_reads real,
    ADD COLUMN disk_writes real,
    ADD COLUMN disk_busy real,
    ADD COLUMN network_drops real;

ALTER TABLE node_health
    ADD COLUMN booted_at timestamptz,
    -- The node's local filesystems, as Velrod last read them
    ADD COLUMN filesystems jsonb;

-- +goose Down
ALTER TABLE node_health DROP COLUMN filesystems, DROP COLUMN booted_at;
ALTER TABLE node_samples_5m DROP COLUMN load, DROP COLUMN cpu_iowait, DROP COLUMN cpu_steal, DROP COLUMN cpu_busiest_core,
    DROP COLUMN disk_read, DROP COLUMN disk_written, DROP COLUMN disk_reads, DROP COLUMN disk_writes, DROP COLUMN disk_busy,
    DROP COLUMN network_drops;
ALTER TABLE node_samples DROP COLUMN load, DROP COLUMN cpu_iowait, DROP COLUMN cpu_steal, DROP COLUMN cpu_busiest_core,
    DROP COLUMN disk_read, DROP COLUMN disk_written, DROP COLUMN disk_reads, DROP COLUMN disk_writes, DROP COLUMN disk_busy,
    DROP COLUMN network_drops;
