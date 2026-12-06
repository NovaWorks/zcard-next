-- Create "plugin_records" table
CREATE TABLE `plugin_records` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `created_at` datetime NOT NULL, `updated_at` datetime NOT NULL, `plugin_id` text NOT NULL, `subsite_id` integer NOT NULL DEFAULT (0), `collection` text NOT NULL, `record_key` text NOT NULL, `ref` text NOT NULL DEFAULT (''), `seq` integer NOT NULL DEFAULT (0), `payload` blob NOT NULL, `expires_at` datetime NULL);
-- Create index "pluginrecord_plugin_id_subsite_id_collection_record_key" to table: "plugin_records"
CREATE UNIQUE INDEX `pluginrecord_plugin_id_subsite_id_collection_record_key` ON `plugin_records` (`plugin_id`, `subsite_id`, `collection`, `record_key`);
-- Create index "pluginrecord_plugin_id_subsite_id_collection_ref_seq" to table: "plugin_records"
CREATE INDEX `pluginrecord_plugin_id_subsite_id_collection_ref_seq` ON `plugin_records` (`plugin_id`, `subsite_id`, `collection`, `ref`, `seq`);
-- Create index "pluginrecord_expires_at" to table: "plugin_records"
CREATE INDEX `pluginrecord_expires_at` ON `plugin_records` (`expires_at`);
-- Create "plugin_record_usages" table
CREATE TABLE `plugin_record_usages` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `created_at` datetime NOT NULL, `updated_at` datetime NOT NULL, `plugin_id` text NOT NULL, `subsite_id` integer NOT NULL DEFAULT (0), `records` integer NOT NULL DEFAULT (0), `bytes` integer NOT NULL DEFAULT (0));
-- Create index "pluginrecordusage_plugin_id_subsite_id" to table: "plugin_record_usages"
CREATE UNIQUE INDEX `pluginrecordusage_plugin_id_subsite_id` ON `plugin_record_usages` (`plugin_id`, `subsite_id`);
