package check

// StorageAvailable is used by the scheduler as well as the database writer.
// A detached or replaced mount requires service restart, never overlay fallback.
func StorageAvailable()bool{return catalogStoragePresent()}
