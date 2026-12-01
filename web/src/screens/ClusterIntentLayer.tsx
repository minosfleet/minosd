// The Intent tab's edit mode for one targeted layer of the intent, or a new
// one (/clusters/<id>/intent/layers/new): the layer's target and text with
// the hub's validation, Save and Delete (screens/LayerPanel.tsx, inline).
// Esc goes back to the tab while nothing typed would be lost.

import { useNavigate, useParams } from "react-router";

import { ClusterFrame } from "../ui/ClusterFrame";
import LayerPanel from "./LayerPanel";

export default function ClusterIntentLayer() {
  const { layerId = "new" } = useParams();
  const navigate = useNavigate();
  const { id = "" } = useParams();
  const back = () => navigate(`/clusters/${id}/intent`);
  return <ClusterFrame>{(c) => <LayerPanel key={layerId} c={c} layerId={layerId} inline onClose={back} />}</ClusterFrame>;
}
