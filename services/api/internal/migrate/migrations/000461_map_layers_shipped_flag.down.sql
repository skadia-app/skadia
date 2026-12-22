-- Before, every map of the installation carried the flag.
UPDATE map_layers SET is_system = true WHERE NOT is_system;
