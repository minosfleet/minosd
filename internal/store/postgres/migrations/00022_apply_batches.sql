-- +goose Up

-- Batches of an apply request: how many workers go at once after the first
-- worker, as the caller wrote it: a number from 1 to 50 ("5") or a
-- percentage of the chosen workers from 1 to 50 ("10%"); NULL for one at a
-- time. The column holds only those hundred texts.
--
-- The session epoch in whose Hello the cluster's agent said that it takes a
-- request's workers in batches, as agent_layers_epoch is for layers.
--
-- One reason joins the closed list: agentCannotBatch (the request has a
-- batch and the cluster's agent does not take batches).
ALTER TABLE clusters ADD COLUMN agent_batches_epoch BIGINT NOT NULL DEFAULT 0;
ALTER TABLE apply_requests ADD COLUMN workers_at_once TEXT CHECK (workers_at_once IS NULL OR workers_at_once IN ('1', '2', '3', '4', '5', '6', '7', '8', '9', '10', '11', '12', '13', '14', '15', '16', '17', '18', '19', '20', '21', '22', '23', '24', '25', '26', '27', '28', '29', '30', '31', '32', '33', '34', '35', '36', '37', '38', '39', '40', '41', '42', '43', '44', '45', '46', '47', '48', '49', '50', '1%', '2%', '3%', '4%', '5%', '6%', '7%', '8%', '9%', '10%', '11%', '12%', '13%', '14%', '15%', '16%', '17%', '18%', '19%', '20%', '21%', '22%', '23%', '24%', '25%', '26%', '27%', '28%', '29%', '30%', '31%', '32%', '33%', '34%', '35%', '36%', '37%', '38%', '39%', '40%', '41%', '42%', '43%', '44%', '45%', '46%', '47%', '48%', '49%', '50%'));
ALTER TABLE apply_requests DROP CONSTRAINT apply_requests_reason_check;
ALTER TABLE apply_requests ADD CONSTRAINT apply_requests_reason_check CHECK (reason IS NULL OR reason IN ('machineNotConfirmed', 'unreachable', 'membersUnknown', 'tooManyMachines', 'busy', 'unexpected', 'intentChanged', 'intentRefused', 'intentUnreadable', 'agentObserves', 'notTaken', 'agentLost', 'canceled', 'chosenMachineGone', 'agentCannotChoose', 'agentCannotLayer', 'machineLayerUnresolved', 'agentCannotRemove', 'agentCannotBatch'));
