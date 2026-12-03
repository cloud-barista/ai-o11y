# collector/

Mount point of [otelcol/install](../../../otelcol/install) (install.sh,
uninstall.sh and the unit) in the Semaphore container, which the collector
playbooks copy to the VM. It stays empty here: compose.yaml mounts the folder
over it, and a mount needs the folder to exist in a read-only mount above it.
