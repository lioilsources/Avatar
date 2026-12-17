-- Rysy přečtené ze selfie vision modelem (JSON objekt atribut → volba).
-- '' = analýza ještě nedoběhla, '{}' = doběhla a nic jistého nenašla.
ALTER TABLE faces ADD COLUMN traits TEXT NOT NULL DEFAULT '';
